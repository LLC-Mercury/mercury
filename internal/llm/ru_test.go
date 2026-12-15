package llm

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func noWait(t *testing.T) {
	t.Helper()
	old, oldIdle := retryDelays, streamIdle
	retryDelays = []time.Duration{0, 0}
	t.Cleanup(func() { retryDelays, streamIdle = old, oldIdle })
}

func sse(w http.ResponseWriter, chunks ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, c := range chunks {
		fmt.Fprintf(w, "data:%s\n\n", c)
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func TestYandexSignsWithFolderAndFallsBack(t *testing.T) {
	noWait(t)
	var gotModel, gotAuth, gotProject string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			http.NotFound(w, r) // the key cannot list models
		case "/v1/chat/completions":
			gotAuth, gotProject = r.Header.Get("Authorization"), r.Header.Get("OpenAI-Project")
			b, _ := io.ReadAll(r.Body)
			gotModel = string(b)
			sse(w, `{"choices":[{"delta":{"content":"ок"}}]}`, `{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":1}}`)
		}
	}))
	defer srv.Close()
	p, err := New(Config{Kind: YandexGPT, APIKey: "AQVN-secret", BaseURL: srv.URL + "/v1", Options: map[string]string{"folder_id": "b1gfolder"}}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	models, err := p.Models(context.Background())
	if err != nil || len(models) != len(yandexFallback) {
		t.Fatalf("models = %v, %v", models, err)
	}
	if gotAuth != "Api-Key AQVN-secret" || gotProject != "b1gfolder" {
		t.Fatalf("auth %q project %q", gotAuth, gotProject)
	}
	if !strings.Contains(gotModel, `"gpt://b1gfolder/yandexgpt-5.1"`) {
		t.Fatalf("model uri not built: %s", gotModel)
	}
	text, u, err := collect(t, p, Request{Model: "yandexgpt-5-pro", Messages: []Message{{Role: "user", Content: "привет"}}})
	if err != nil || text != "ок" || u.OutputTokens != 1 {
		t.Fatalf("stream = %q %+v %v", text, u, err)
	}
	if _, err := New(Config{Kind: YandexGPT, APIKey: "k"}, srv.Client()); err == nil {
		t.Fatal("folder must be required")
	}
	if h := yandexHeaders("t1.iam-token", "f"); h["Authorization"] != "Bearer t1.iam-token" {
		t.Fatalf("iam token: %v", h)
	}
}

func TestYandexModelList(t *testing.T) {
	for in, want := range map[string]string{
		"gpt://b1g/yandexgpt-5.1/latest": "yandexgpt-5.1",
		"gpt://b1g/yandexgpt/rc":         "yandexgpt/rc",
		"aliceai-llm":                    "aliceai-llm",
	} {
		if got, ok := yandexShort(in); !ok || got != want {
			t.Errorf("%s -> %q %v", in, got, ok)
		}
	}
	if _, ok := yandexShort("emb://b1g/text-search-doc/latest"); ok {
		t.Error("embedding model listed as chat")
	}
}

func TestGigaChatTokenIsCachedAndRenewed(t *testing.T) {
	noWait(t)
	var oauthCalls, chatCalls atomic.Int32
	var gotBasic, gotScope, gotRqUID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth":
			n := oauthCalls.Add(1)
			_ = r.ParseForm()
			gotBasic, gotScope, gotRqUID = r.Header.Get("Authorization"), r.Form.Get("scope"), r.Header.Get("RqUID")
			fmt.Fprintf(w, `{"access_token":"tok-%d","expires_at":%d}`, n, time.Now().Add(30*time.Minute).UnixMilli())
		case "/api/v1/models":
			if r.Header.Get("User-Agent") == "" {
				w.WriteHeader(403)
				return
			}
			fmt.Fprint(w, `{"data":[{"id":"GigaChat-2-Max","type":"chat"},{"id":"Embeddings","type":"embedder"}]}`)
		case "/api/v1/chat/completions":
			n := chatCalls.Add(1)
			if n == 1 { // the first token was revoked early
				w.WriteHeader(401)
				fmt.Fprint(w, `{"status":401,"message":"Unauthorized"}`)
				return
			}
			if r.Header.Get("Authorization") != "Bearer tok-2" {
				t.Errorf("renewed token not used: %s", r.Header.Get("Authorization"))
			}
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), "stream_options") || !strings.Contains(string(b), `"temperature":0.01`) {
				t.Errorf("body: %s", b)
			}
			sse(w, `{"choices":[{"delta":{"content":"Здравствуйте"}}]}`)
		}
	}))
	defer srv.Close()
	old := gigaOAuthURL
	gigaOAuthURL = srv.URL + "/oauth"
	defer func() { gigaOAuthURL = old }()

	p, err := New(Config{Kind: GigaChat, APIKey: "client-id:client-secret", BaseURL: srv.URL + "/api/v1",
		Options: map[string]string{"scope": "GIGACHAT_API_PERS"}}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	models, err := p.Models(context.Background())
	if err != nil || len(models) != 1 || models[0].ID != "GigaChat-2-Max" {
		t.Fatalf("models = %v, %v", models, err)
	}
	if gotBasic != "Basic "+base64.StdEncoding.EncodeToString([]byte("client-id:client-secret")) || gotScope != "GIGACHAT_API_PERS" || len(gotRqUID) != 36 {
		t.Fatalf("oauth request: %q %q %q", gotBasic, gotScope, gotRqUID)
	}
	zero := 0.0
	text, _, err := collect(t, p, Request{Model: "GigaChat-2-Max", Messages: []Message{{Role: "user", Content: "привет"}}, Params: Params{Temperature: &zero}})
	if err != nil || text != "Здравствуйте" {
		t.Fatalf("stream = %q %v", text, err)
	}
	if oauthCalls.Load() != 2 {
		t.Fatalf("oauth calls = %d, want 2 (one cached, one renewal)", oauthCalls.Load())
	}
}

func TestRetriesOverloadButNotBadKey(t *testing.T) {
	noWait(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		switch {
		case r.Header.Get("Authorization") == "Bearer bad":
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":{"message":"invalid key"}}`)
		case n < 3:
			w.WriteHeader(503)
		default:
			sse(w, `{"choices":[{"delta":{"content":"ok"}}]}`)
		}
	}))
	defer srv.Close()
	p, _ := New(Config{Kind: OpenAICompatible, APIKey: "good", BaseURL: srv.URL}, srv.Client())
	if text, _, err := collect(t, p, Request{Model: "m"}); err != nil || text != "ok" || calls.Load() != 3 {
		t.Fatalf("after retries: %q %v calls=%d", text, err, calls.Load())
	}
	calls.Store(10)
	bad, _ := New(Config{Kind: OpenAICompatible, APIKey: "bad", BaseURL: srv.URL}, srv.Client())
	_, _, err := collect(t, bad, Request{Model: "m"})
	var pe *ProviderError
	if !errors.As(err, &pe) || pe.Status != 401 || calls.Load() != 11 {
		t.Fatalf("bad key: %v calls=%d", err, calls.Load())
	}
}

func TestStalledStreamIsCut(t *testing.T) {
	noWait(t)
	streamIdle = 150 * time.Millisecond
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"нач\"}}]}\n\n")
		w.(http.Flusher).Flush()
		<-release
	}))
	defer srv.Close()
	defer close(release)
	p, _ := New(Config{Kind: OpenAICompatible, BaseURL: srv.URL}, srv.Client())
	text, _, err := collect(t, p, Request{Model: "m"})
	if !errors.Is(err, ErrStalled) || text != "нач" {
		t.Fatalf("got %q, %v", text, err)
	}
}

func TestStreamOptionsFallback(t *testing.T) {
	noWait(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "stream_options") {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":{"message":"Unrecognized request argument: stream_options"}}`)
			return
		}
		sse(w, `{"choices":[{"delta":{"content":"ok"}}]}`)
	}))
	defer srv.Close()
	p, _ := New(Config{Kind: OpenAICompatible, BaseURL: srv.URL}, srv.Client())
	if text, _, err := collect(t, p, Request{Model: "m"}); err != nil || text != "ok" {
		t.Fatalf("%q %v", text, err)
	}
}

func TestIsLocal(t *testing.T) {
	for u, want := range map[string]bool{
		"http://localhost:11434/v1":   true,
		"http://127.0.0.1:1234/v1":    true,
		"http://192.168.1.20:8000/v1": true,
		"http://ollama:11434/v1":      true,
		"http://gpu.lan/v1":           true,
		"https://api.openai.com/v1":   false,
		"https://8.8.8.8/v1":          false,
		"https://api.giga.chat/v1":    false,
	} {
		if IsLocal(u) != want {
			t.Errorf("IsLocal(%s) = %v", u, !want)
		}
	}
}
