package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRerankResponseShapes(t *testing.T) {
	noWait(t)
	var got map[string]any
	var path, auth, accept string
	reply := ""
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth, accept = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Accept")
		got = nil
		json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(status)
		fmt.Fprint(w, reply)
	}))
	defer srv.Close()
	docs := []string{"про доставку", "про возврат", "про парковку"}
	ctx := context.Background()

	p, _ := New(Config{Kind: OpenAICompatible, APIKey: "k", BaseURL: srv.URL + "/v1"}, srv.Client())
	rr, err := RerankerOf(p)
	if err != nil {
		t.Fatal(err)
	}

	// Jina / Cohere v2 / vLLM: "results" with relevance_score and usage.total_tokens.
	reply = `{"model":"m","usage":{"total_tokens":42},"results":[{"index":1,"relevance_score":0.91,"document":{"text":"x"}},{"index":0,"relevance_score":0.2},{"index":2,"relevance_score":0.05}]}`
	res, u, err := rr.Rerank(ctx, "jina-reranker-v2-base-multilingual", "как вернуть", docs, 0)
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/rerank" || auth != "Bearer k" || accept != "application/json" {
		t.Fatalf("request %s %q %q", path, auth, accept)
	}
	if got["model"] != "jina-reranker-v2-base-multilingual" || got["query"] != "как вернуть" || len(got["documents"].([]any)) != 3 {
		t.Fatalf("body %v", got)
	}
	if _, ok := got["top_n"]; ok {
		t.Fatalf("asking for all documents should not send top_n: %v", got)
	}
	if len(res) != 3 || res[0].Index != 1 || res[0].Score != 0.91 || u.InputTokens != 42 {
		t.Fatalf("results %+v usage %+v", res, u)
	}

	// top_n is sent when fewer than all are wanted.
	if _, _, err := rr.Rerank(ctx, "m", "q", docs, 2); err != nil || got["top_n"].(float64) != 2 {
		t.Fatalf("top_n: %v %v", got, err)
	}

	// Voyage: "data" items; Cohere: meta.billed_units.
	reply = `{"object":"list","data":[{"relevance_score":0.7,"index":2},{"relevance_score":0.1,"index":0}],"usage":{"total_tokens":17}}`
	res, u, err = rr.Rerank(ctx, "rerank-2", "q", docs, 0)
	if err != nil || len(res) != 2 || res[0].Index != 2 || u.InputTokens != 17 {
		t.Fatalf("voyage shape: %+v %+v %v", res, u, err)
	}
	reply = `{"id":"x","results":[{"index":0,"relevance_score":0.5}],"meta":{"billed_units":{"search_units":1,"input_tokens":9}}}`
	if _, u, err = rr.Rerank(ctx, "rerank-v3.5", "q", docs, 0); err != nil || u.InputTokens != 9 {
		t.Fatalf("cohere usage: %+v %v", u, err)
	}
	// No usage at all: tokens are estimated, never zero.
	reply = `{"results":[{"index":0,"relevance_score":0.5}]}`
	if _, u, err = rr.Rerank(ctx, "m", "q", docs, 0); err != nil || u.InputTokens == 0 {
		t.Fatalf("estimated usage: %+v %v", u, err)
	}
	// Raw logits from a self-hosted server become 0..1, order kept.
	reply = `{"results":[{"index":0,"relevance_score":4.2},{"index":1,"relevance_score":-3.1}]}`
	res, _, err = rr.Rerank(ctx, "BAAI/bge-reranker-v2-m3", "q", docs, 0)
	if err != nil || res[0].Score <= 0.9 || res[1].Score >= 0.1 || math.IsNaN(res[0].Score) {
		t.Fatalf("logits: %+v %v", res, err)
	}
	// Bad indexes and duplicates are dropped; nothing usable is an error.
	reply = `{"results":[{"index":7,"relevance_score":0.5},{"relevance_score":0.5}]}`
	if _, _, err = rr.Rerank(ctx, "m", "q", docs, 0); err == nil {
		t.Fatal("empty results accepted")
	}
	reply = `not json`
	if _, _, err = rr.Rerank(ctx, "m", "q", docs, 0); err == nil {
		t.Fatal("junk accepted")
	}

	// Errors are provider errors with the provider's message.
	status, reply = 401, `{"detail":"x","message":"invalid api token"}`
	_, _, err = rr.Rerank(ctx, "m", "q", docs, 0)
	var pe *ProviderError
	if !errors.As(err, &pe) || !pe.Unauthorized() || pe.Message != "invalid api token" {
		t.Fatalf("401: %v", err)
	}
	status, reply = 404, `{"error":{"message":"model not found"}}`
	if _, _, err = rr.Rerank(ctx, "m", "q", docs, 0); !errors.As(err, &pe) || pe.Status != 404 || pe.Message != "model not found" {
		t.Fatalf("404: %v", err)
	}
}

func TestVoyageTopKAndNoRerank(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		fmt.Fprint(w, `{"data":[{"index":0,"relevance_score":0.3}]}`)
	}))
	defer srv.Close()
	p := &openAI{base: "https://api.voyageai.com/v1", client: &http.Client{Transport: rewrite{srv.URL}}, kind: OpenAICompatible}
	if _, _, err := p.Rerank(context.Background(), "rerank-2", "q", []string{"a", "b", "c"}, 1); err != nil {
		t.Fatal(err)
	}
	if got["top_k"].(float64) != 1 || got["top_n"] != nil {
		t.Fatalf("voyage body %v", got)
	}

	for _, kind := range []Kind{OpenAI, YandexGPT, Anthropic, Gemini} {
		cfg := Config{Kind: kind, APIKey: "k", Options: map[string]string{"folder_id": "f", "scope": "GIGACHAT_API_PERS"}}
		prov, err := New(cfg, http.DefaultClient)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := RerankerOf(prov); !errors.Is(err, ErrNoRerank) {
			t.Fatalf("%s reranks: %v", kind, err)
		}
	}
	if info, _ := Info(OpenAICompatible); !info.Rerank || len(info.RerankModels) == 0 {
		t.Fatalf("catalog %+v", info)
	}
}

// rewrite sends every request to a test server, keeping the path.
type rewrite struct{ base string }

func (r rewrite) RoundTrip(req *http.Request) (*http.Response, error) {
	u := *req.URL
	target, _ := http.NewRequestWithContext(req.Context(), req.Method, r.base+u.Path, req.Body)
	target.Header = req.Header
	return http.DefaultTransport.RoundTrip(target)
}
