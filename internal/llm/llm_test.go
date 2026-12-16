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
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

func collect(t *testing.T, p Provider, req Request) (string, Usage, error) {
	t.Helper()
	var b strings.Builder
	u, err := p.Stream(context.Background(), req, func(s string) error { b.WriteString(s); return nil })
	return b.String(), u, err
}

func TestOpenAICompatibleStream(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"llama3"},{"id":"qwen"}]}`)
		case "/v1/chat/completions":
			if r.Header.Get("Authorization") != "Bearer k" {
				w.WriteHeader(401)
				fmt.Fprint(w, `{"error":{"message":"bad key"}}`)
				return
			}
			json.NewDecoder(r.Body).Decode(&got)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"При\"}}]}\n\n")
			fmt.Fprint(w, ": keep-alive\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"вет\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":2}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		}
	}))
	defer srv.Close()

	p, _ := New(Config{Kind: OpenAICompatible, APIKey: "k", BaseURL: srv.URL + "/v1/"}, srv.Client())
	models, err := p.Models(context.Background())
	if err != nil || len(models) != 2 || models[0].ID != "llama3" {
		t.Fatalf("models %v %v", models, err)
	}
	temp := 0.3
	text, u, err := collect(t, p, Request{Model: "llama3", System: "be brief", Messages: []Message{{Role: "user", Content: "hi"}},
		Params: Params{Temperature: &temp, MaxTokens: 50}})
	if err != nil || text != "Привет" || u.InputTokens != 7 || u.OutputTokens != 2 {
		t.Fatalf("text %q usage %+v err %v", text, u, err)
	}
	msgs := got["messages"].([]any)
	if msgs[0].(map[string]any)["role"] != "system" || got["max_tokens"].(float64) != 50 || got["temperature"].(float64) != 0.3 {
		t.Fatalf("request body %v", got)
	}

	bad, _ := New(Config{Kind: OpenAICompatible, APIKey: "wrong", BaseURL: srv.URL + "/v1"}, srv.Client())
	_, _, err = collect(t, bad, Request{Model: "llama3", Messages: []Message{{Role: "user", Content: "hi"}}})
	var pe *ProviderError
	if !errors.As(err, &pe) || !pe.Unauthorized() || pe.Message != "bad key" {
		t.Fatalf("want unauthorized provider error, got %v", err)
	}
}

func TestAnthropicStream(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "k" || r.Header.Get("anthropic-version") == "" {
			w.WriteHeader(401)
			return
		}
		json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range []string{
			`event: message_start` + "\n" + `data: {"type":"message_start","message":{"usage":{"input_tokens":12,"output_tokens":1}}}`,
			`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"Hel"}}`,
			`event: ping` + "\n" + `data: {"type":"ping"}`,
			`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"lo"}}`,
			`event: message_delta` + "\n" + `data: {"type":"message_delta","usage":{"output_tokens":5}}`,
			`event: message_stop` + "\n" + `data: {"type":"message_stop"}`,
		} {
			fmt.Fprint(w, ev+"\n\n")
		}
	}))
	defer srv.Close()
	p, _ := New(Config{Kind: Anthropic, APIKey: "k", BaseURL: srv.URL}, srv.Client())
	text, u, err := collect(t, p, Request{Model: "m", System: "sys", Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil || text != "Hello" || u.InputTokens != 12 || u.OutputTokens != 5 {
		t.Fatalf("text %q usage %+v err %v", text, u, err)
	}
	if got["system"] != "sys" || got["max_tokens"].(float64) != 4096 {
		t.Fatalf("request body %v", got)
	}
}

func TestGeminiStream(t *testing.T) {
	var got map[string]any
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path + "?" + r.URL.RawQuery
		if r.Header.Get("x-goog-api-key") != "k" {
			w.WriteHeader(403)
			fmt.Fprint(w, `{"error":{"code":403,"message":"API key not valid"}}`)
			return
		}
		json.NewDecoder(r.Body).Decode(&got)
		fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"Ку\"}],\"role\":\"model\"}}]}\r\n\r\n")
		fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"-ку\"}],\"role\":\"model\"}}],\"usageMetadata\":{\"promptTokenCount\":3,\"candidatesTokenCount\":2,\"thoughtsTokenCount\":4}}\r\n\r\n")
	}))
	defer srv.Close()
	p, _ := New(Config{Kind: Gemini, APIKey: "k", BaseURL: srv.URL}, srv.Client())
	text, u, err := collect(t, p, Request{Model: "gemini-x", System: "sys", Messages: []Message{
		{Role: "user", Content: "a"}, {Role: "assistant", Content: "b"}, {Role: "user", Content: "c"}}})
	if err != nil || text != "Ку-ку" || u.InputTokens != 3 || u.OutputTokens != 6 {
		t.Fatalf("text %q usage %+v err %v", text, u, err)
	}
	if path != "/models/gemini-x:streamGenerateContent?alt=sse" {
		t.Fatalf("path %s", path)
	}
	contents := got["contents"].([]any)
	if contents[1].(map[string]any)["role"] != "model" || got["systemInstruction"] == nil {
		t.Fatalf("request body %v", got)
	}

	bad, _ := New(Config{Kind: Gemini, APIKey: "x", BaseURL: srv.URL}, srv.Client())
	_, err = bad.Models(context.Background())
	var pe *ProviderError
	if !errors.As(err, &pe) || !pe.Unauthorized() || pe.Message != "API key not valid" {
		t.Fatalf("want unauthorized, got %v", err)
	}
}

func TestStreamCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	p, _ := New(Config{Kind: OpenAICompatible, BaseURL: srv.URL}, srv.Client())
	ctx, cancel := context.WithCancel(context.Background())
	var text string
	_, err := p.Stream(ctx, Request{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, func(s string) error {
		text += s
		cancel()
		return nil
	})
	if text != "a" || err == nil {
		t.Fatalf("text %q err %v", text, err)
	}
}

func TestApilsinChecksKeyAndFiltersModels(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models": // public, like the real service
			fmt.Fprint(w, `{"data":[
				{"id":"claude-sonnet-5-5","name":"Claude Sonnet","input_price_per_million_tokens":0.19},
				{"id":"glm-5-4","alias_of":"glm-5.4"},
				{"id":"glm-5.4","input_price_per_million_tokens":0.06},
				{"id":"nano-banana","price_per_request":0.02},
				{"id":"whisper-large-v3-turbo","price_per_request":0.001}]}`)
		case "/v1/balance":
			if r.Header.Get("Authorization") != "Bearer sk-apilsin-good" {
				w.WriteHeader(401)
				fmt.Fprint(w, `{"error":{"message":"invalid api key","type":"apilsin_error"}}`)
				return
			}
			fmt.Fprint(w, `{"balance":1.5}`)
		case "/v1/chat/completions":
			json.NewDecoder(r.Body).Decode(&got)
			w.WriteHeader(402)
			fmt.Fprint(w, `{"error":{"message":"insufficient balance","type":"apilsin_error"}}`)
		}
	}))
	defer srv.Close()

	bad, _ := New(Config{Kind: Apilsin, APIKey: "sk-apilsin-bad", BaseURL: srv.URL + "/v1"}, srv.Client())
	var pe *ProviderError
	if _, err := bad.Models(context.Background()); !errors.As(err, &pe) || !pe.Unauthorized() {
		t.Fatalf("a bad key must fail even though the model list is public: %v", err)
	}
	p, _ := New(Config{Kind: Apilsin, APIKey: "sk-apilsin-good", BaseURL: srv.URL + "/v1"}, srv.Client())
	models, err := p.Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	if strings.Join(ids, ",") != "claude-sonnet-5-5,glm-5.4" || models[0].Name != "Claude Sonnet" {
		t.Fatalf("want chat models only, got %v", models)
	}

	_, _, err = collect(t, p, Request{Model: "glm-5.4", System: "sys", Messages: []Message{{Role: "user", Content: "hi"}}, Params: Params{MaxTokens: 10}})
	if !errors.As(err, &pe) || pe.Status != 402 || pe.Message != "insufficient balance" {
		t.Fatalf("want 402, got %v", err)
	}
	if got["messages"].([]any)[0].(map[string]any)["role"] != "system" || got["max_tokens"].(float64) != 10 {
		t.Fatalf("aggregators get the standard system role and max_tokens: %v", got)
	}
}

func TestAggregatorDefaults(t *testing.T) {
	for kind, base := range map[Kind]string{AnyModel: "https://anymodel.org/v1", Apilsin: "https://apils.in/v1"} {
		info, ok := Info(kind)
		if !ok || info.DefaultBaseURL != base || info.NeedsBaseURL || info.KeyOptional || info.KeysURL == "" {
			t.Fatalf("%s: %+v", kind, info)
		}
		p, err := New(Config{Kind: kind, APIKey: "k"}, http.DefaultClient)
		if err != nil || p.(*openAI).base != base {
			t.Fatalf("%s: %v", kind, err)
		}
	}
}

func TestModelPricesFromList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[
			{"id":"a","currency":"USD","input_price_per_million_tokens":0.5,"output_price_per_million_tokens":2},
			{"id":"b","pricing":{"prompt":"0.000003","completion":"0.000015"}},
			{"id":"c","currency":"RUB","input_price_per_million_tokens":50,"output_price_per_million_tokens":200},
			{"id":"d"}]}`)
	}))
	defer srv.Close()
	p, _ := New(Config{Kind: OpenAICompatible, BaseURL: srv.URL}, srv.Client())
	models, err := p.Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*Price{}
	for _, m := range models {
		got[m.ID] = m.Price
	}
	if got["a"] == nil || got["a"].Input != 0.5 || got["a"].Output != 2 {
		t.Fatalf("a: %+v", got["a"])
	}
	if got["b"] == nil || math.Abs(got["b"].Input-3) > 1e-9 || math.Abs(got["b"].Output-15) > 1e-9 {
		t.Fatalf("b: %+v", got["b"])
	}
	if got["c"] != nil || got["d"] != nil {
		t.Fatal("prices in other currencies or missing prices must be left out")
	}
}

// A long provider message in Russian is cut on a character boundary.
func TestReadErrorKeepsUTF8(t *testing.T) {
	body, _ := json.Marshal(map[string]any{"error": map[string]any{"message": "!" + strings.Repeat("ошибка ", 100)}})
	err := readError(&http.Response{StatusCode: 400, Body: io.NopCloser(bytes.NewReader(body))})
	var pe *ProviderError
	if !errors.As(err, &pe) || !strings.HasPrefix(pe.Message, "!ошибка") || !utf8.ValidString(pe.Message) {
		t.Fatalf("message %q", err)
	}
}
