package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
)

// RerankResult is one document's relevance to a query. Index points into the
// documents sent; Score is 0..1, higher is better.
type RerankResult struct {
	Index int
	Score float64
}

// Reranker orders documents by how well they answer a query. A rerank model
// reads the query and each document together, which judges relevance better
// than comparing embeddings.
type Reranker interface {
	// Rerank scores docs for query. topN <= 0 or >= len(docs) asks for all of them.
	Rerank(ctx context.Context, model, query string, docs []string, topN int) ([]RerankResult, Usage, error)
}

// ErrNoRerank means the provider has no rerank endpoint.
var ErrNoRerank = errors.New("provider has no rerank models")

// RerankerOf returns p's reranker, or ErrNoRerank. OpenAI-compatible servers
// and the aggregators speak the /rerank format of Jina, Cohere, Voyage, vLLM
// and Infinity; OpenAI itself and the other clouds have no such endpoint.
func RerankerOf(p Provider) (Reranker, error) {
	if o, ok := p.(*openAI); ok {
		if canRerank(o.kind) {
			return o, nil
		}
		return nil, ErrNoRerank
	}
	if r, ok := p.(Reranker); ok {
		return r, nil
	}
	return nil, ErrNoRerank
}

func canRerank(k Kind) bool {
	switch k {
	case OpenAICompatible, AnyModel, Apilsin:
		return true
	}
	return false
}

// RerankModels suggests rerank models per provider. They are served by Jina
// (https://api.jina.ai/v1), Voyage (https://api.voyageai.com/v1), Cohere
// (https://api.cohere.com/v2) or a self-hosted vLLM / Infinity server, all
// connected as an OpenAI-compatible provider.
var RerankModels = map[Kind][]string{
	OpenAICompatible: {"jina-reranker-v2-base-multilingual", "rerank-2", "rerank-v3.5", "BAAI/bge-reranker-v2-m3"},
}

func init() {
	for i := range Catalog {
		Catalog[i].Rerank = canRerank(Catalog[i].Kind)
		Catalog[i].RerankModels = RerankModels[Catalog[i].Kind]
	}
}

// maxRerankDocs bounds one request; callers rerank a few dozen candidates.
const maxRerankDocs = 1000

func (p *openAI) Rerank(ctx context.Context, model, query string, docs []string, topN int) ([]RerankResult, Usage, error) {
	if len(docs) == 0 {
		return nil, Usage{}, nil
	}
	if len(docs) > maxRerankDocs {
		return nil, Usage{}, fmt.Errorf("at most %d documents can be reranked at once", maxRerankDocs)
	}
	body := map[string]any{"model": model, "query": query, "documents": docs}
	if topN > 0 && topN < len(docs) {
		// Voyage calls it top_k; everyone else top_n. Asking for all omits it.
		if strings.Contains(p.base, "voyageai.com") {
			body["top_k"] = topN
		} else {
			body["top_n"] = topN
		}
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, Usage{}, err
	}
	var res rerankResponse
	err = p.call(ctx, func(h map[string]string) error {
		resp, err := send(ctx, p.client, func() (*http.Request, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.base+"/rerank", bytes.NewReader(b))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json")
			for k, v := range h {
				req.Header.Set(k, v)
			}
			return req, nil
		})
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&res); err != nil {
			return fmt.Errorf("unreadable rerank response: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, Usage{}, err
	}
	return res.parse(query, docs)
}

// rerankResponse covers the shapes in use: {"results": [...]} from Jina,
// Cohere v2, vLLM and Infinity; {"data": [...]} from Voyage.
type rerankResponse struct {
	Results []rerankItem `json:"results"`
	Data    []rerankItem `json:"data"`
	Usage   struct {
		TotalTokens  int `json:"total_tokens"`
		PromptTokens int `json:"prompt_tokens"`
	} `json:"usage"`
	Meta struct {
		BilledUnits struct {
			InputTokens int `json:"input_tokens"`
		} `json:"billed_units"`
		Tokens struct {
			InputTokens int `json:"input_tokens"`
		} `json:"tokens"`
	} `json:"meta"`
}

type rerankItem struct {
	Index          *int     `json:"index"`
	RelevanceScore *float64 `json:"relevance_score"`
	Score          *float64 `json:"score"`
}

func (r *rerankResponse) parse(query string, docs []string) ([]RerankResult, Usage, error) {
	items := r.Results
	if len(items) == 0 {
		items = r.Data
	}
	out := make([]RerankResult, 0, len(items))
	seen := make(map[int]bool, len(items))
	outside := false
	for _, it := range items {
		score := it.RelevanceScore
		if score == nil {
			score = it.Score
		}
		if it.Index == nil || score == nil || *it.Index < 0 || *it.Index >= len(docs) || seen[*it.Index] {
			continue
		}
		if math.IsNaN(*score) || math.IsInf(*score, 0) {
			continue
		}
		seen[*it.Index] = true
		out = append(out, RerankResult{Index: *it.Index, Score: *score})
		outside = outside || *score < 0 || *score > 1
	}
	if len(out) == 0 {
		return nil, Usage{}, errors.New("the rerank response has no results")
	}
	// Some self-hosted servers return raw logits; squash them into 0..1.
	if outside {
		for i := range out {
			out[i].Score = 1 / (1 + math.Exp(-out[i].Score))
		}
	}
	tokens := r.Usage.TotalTokens
	for _, t := range []int{r.Usage.PromptTokens, r.Meta.BilledUnits.InputTokens, r.Meta.Tokens.InputTokens} {
		if tokens == 0 {
			tokens = t
		}
	}
	if tokens == 0 {
		// Cohere bills search units; count tokens so spend has something to price.
		tokens = estimateTokens(docs) + EstimateTokens(query)*len(docs)
	}
	return out, Usage{InputTokens: tokens}, nil
}
