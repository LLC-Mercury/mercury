package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Purpose tells an embedding model what a text is for. Some providers use
// different models or task types for stored documents and for search queries.
type Purpose int

const (
	ForDocument Purpose = iota
	ForQuery
)

// Embedder turns texts into vectors. Vectors come back in input order.
type Embedder interface {
	Embed(ctx context.Context, model string, texts []string, purpose Purpose) ([][]float32, Usage, error)
}

// ErrNoEmbeddings means the provider has no embedding models.
var ErrNoEmbeddings = errors.New("provider has no embedding models")

// EmbedderOf returns p's embedder, or ErrNoEmbeddings.
func EmbedderOf(p Provider) (Embedder, error) {
	if e, ok := p.(Embedder); ok {
		return e, nil
	}
	return nil, ErrNoEmbeddings
}

// EmbeddingModels suggests embedding models per provider, the usual choice first.
// Any other model the provider serves can be typed by hand.
var EmbeddingModels = map[Kind][]string{
	Gemini:           {"gemini-embedding-001"},
	YandexGPT:        {"text-search-doc"},
	GigaChat:         {"Embeddings", "EmbeddingsGigaR"},
	Apilsin:          {"text-embedding-3-small", "text-embedding-3-large"},
	OpenAI:           {"text-embedding-3-small", "text-embedding-3-large"},
	OpenAICompatible: {"bge-m3", "nomic-embed-text"},
}

func init() {
	for i := range Catalog {
		Catalog[i].EmbeddingModels = EmbeddingModels[Catalog[i].Kind]
	}
}

// maxEmbedBatch is the most texts sent in one request; callers may pass more.
const maxEmbedBatch = 64

func (p *openAI) Embed(ctx context.Context, model string, texts []string, purpose Purpose) ([][]float32, Usage, error) {
	var total Usage
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += maxEmbedBatch {
		batch := texts[start:min(start+maxEmbedBatch, len(texts))]
		vecs, u, err := p.embedBatch(ctx, model, batch, purpose)
		if err != nil {
			return nil, total, err
		}
		out = append(out, vecs...)
		total.InputTokens += u.InputTokens
	}
	return out, total, nil
}

func (p *openAI) embedModel(model string, purpose Purpose) string {
	if p.kind != YandexGPT || strings.Contains(model, "://") {
		return model
	}
	// Yandex pairs a document model with a query model.
	if purpose == ForQuery && model == "text-search-doc" {
		model = "text-search-query"
	}
	return "emb://" + strings.TrimSpace(p.opts["folder_id"]) + "/" + model + "/latest"
}

func (p *openAI) embedBatch(ctx context.Context, model string, texts []string, purpose Purpose) ([][]float32, Usage, error) {
	body := map[string]any{"model": p.embedModel(model, purpose), "input": texts}
	if p.kind == OpenAI || p.kind == Apilsin {
		body["encoding_format"] = "float"
	}
	var res struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
		Usage struct {
			PromptTokens int `json:"prompt_tokens"`
			TotalTokens  int `json:"total_tokens"`
		} `json:"usage"`
	}
	err := p.call(ctx, func(h map[string]string) error {
		resp, err := postJSON(ctx, p.client, p.base+"/embeddings", body, h)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		return json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&res)
	})
	if err != nil {
		return nil, Usage{}, err
	}
	if len(res.Data) != len(texts) {
		return nil, Usage{}, fmt.Errorf("provider returned %d embeddings for %d texts", len(res.Data), len(texts))
	}
	out := make([][]float32, len(texts))
	for i, d := range res.Data {
		idx := d.Index
		if idx < 0 || idx >= len(out) || out[idx] != nil {
			idx = i
		}
		out[idx] = d.Embedding
	}
	tokens := res.Usage.PromptTokens
	if tokens == 0 {
		tokens = res.Usage.TotalTokens
	}
	if tokens == 0 {
		tokens = estimateTokens(texts)
	}
	return out, Usage{InputTokens: tokens}, nil
}

func (p *gemini) Embed(ctx context.Context, model string, texts []string, purpose Purpose) ([][]float32, Usage, error) {
	task := "RETRIEVAL_DOCUMENT"
	if purpose == ForQuery {
		task = "RETRIEVAL_QUERY"
	}
	name := "models/" + strings.TrimPrefix(model, "models/")
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += maxEmbedBatch {
		batch := texts[start:min(start+maxEmbedBatch, len(texts))]
		reqs := make([]map[string]any, len(batch))
		for i, t := range batch {
			reqs[i] = map[string]any{"model": name, "content": geminiContent{Parts: []geminiPart{{Text: t}}}, "taskType": task}
		}
		resp, err := postJSON(ctx, p.client, p.base+"/"+name+":batchEmbedContents", map[string]any{"requests": reqs}, p.headers())
		if err != nil {
			return nil, Usage{}, err
		}
		var res struct {
			Embeddings []struct {
				Values []float32 `json:"values"`
			} `json:"embeddings"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&res)
		_ = resp.Body.Close()
		if err != nil {
			return nil, Usage{}, err
		}
		if len(res.Embeddings) != len(batch) {
			return nil, Usage{}, fmt.Errorf("provider returned %d embeddings for %d texts", len(res.Embeddings), len(batch))
		}
		for _, e := range res.Embeddings {
			out = append(out, e.Values)
		}
	}
	// Gemini does not report embedding tokens.
	return out, Usage{InputTokens: estimateTokens(texts)}, nil
}

// estimateTokens is a rough count for providers that do not report one:
// about 4 characters per token for Latin text, 2.5 for Cyrillic.
func estimateTokens(texts []string) int {
	n := 0
	for _, t := range texts {
		n += EstimateTokens(t)
	}
	return n
}

// EstimateTokens guesses how many tokens text takes.
func EstimateTokens(text string) int {
	var latin, other int
	for _, r := range text {
		if r < 0x80 {
			latin++
		} else {
			other++
		}
	}
	return (latin+3)/4 + (other*2+4)/5
}
