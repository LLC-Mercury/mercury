package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"hash/fnv"
	"log"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// mockModel is a small OpenAI-compatible server with fixed latency, so the
// benchmark measures Mercury and not a model: time to first token, tokens per
// second and embeddings latency are settings.
type mockModel struct {
	TTFT   time.Duration // first token
	TPS    float64       // tokens per second after the first
	Tokens int           // tokens in every answer
	Embed  time.Duration // one embeddings call
	Dims   int
	chat   atomic.Int64
	embed  atomic.Int64
	words  sync.Map
	wordN  atomic.Int64
}

func (m *mockModel) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"object":"list","data":[{"id":"mock-chat","object":"model"},{"id":"mock-embed","object":"model"}]}`)
	})
	mux.HandleFunc("POST /v1/chat/completions", m.chatCompletions)
	mux.HandleFunc("POST /v1/embeddings", m.embeddings)
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"chat_calls":%d,"embedding_calls":%d}`, m.chat.Load(), m.embed.Load())
	})
	return mux
}

func (m *mockModel) chatCompletions(w http.ResponseWriter, r *http.Request) {
	m.chat.Add(1)
	var in struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	words := make([]string, m.Tokens)
	for i := range words {
		words[i] = "tok" + fmt.Sprint(i%10) + " "
	}
	if !in.Stream {
		time.Sleep(m.TTFT + time.Duration(float64(m.Tokens-1)/m.TPS*float64(time.Second)))
		w.Header().Set("Content-Type", "application/json")
		b, _ := json.Marshal(map[string]any{"id": "mock", "object": "chat.completion", "model": in.Model,
			"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]string{"role": "assistant", "content": strings.Join(words, "")}}},
			"usage":   map[string]int{"prompt_tokens": 20, "completion_tokens": m.Tokens, "total_tokens": 20 + m.Tokens}})
		_, _ = w.Write(b)
		return
	}
	fl, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	chunk := func(delta string, finish any) {
		b, _ := json.Marshal(map[string]any{"id": "mock", "object": "chat.completion.chunk", "model": in.Model,
			"choices": []any{map[string]any{"index": 0, "delta": map[string]string{"content": delta}, "finish_reason": finish}}})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		if fl != nil {
			fl.Flush()
		}
	}
	sleep(r, m.TTFT)
	per := time.Duration(float64(time.Second) / m.TPS)
	for i, t := range words {
		if i > 0 {
			sleep(r, per)
		}
		chunk(t, nil)
	}
	chunk("", "stop")
	b, _ := json.Marshal(map[string]any{"id": "mock", "object": "chat.completion.chunk", "model": in.Model, "choices": []any{},
		"usage": map[string]int{"prompt_tokens": 20, "completion_tokens": m.Tokens, "total_tokens": 20 + m.Tokens}})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
	if fl != nil {
		fl.Flush()
	}
}

func sleep(r *http.Request, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-r.Context().Done():
	}
}

// embeddings returns a bag-of-words vector: every word adds a fixed pseudo-random
// direction, so texts that share words are close, as a real model would roughly do.
func (m *mockModel) embeddings(w http.ResponseWriter, r *http.Request) {
	m.embed.Add(1)
	var in struct {
		Model string `json:"model"`
		Input any    `json:"input"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, `{"error":{"message":"bad json"}}`, 400)
		return
	}
	var texts []string
	switch v := in.Input.(type) {
	case string:
		texts = []string{v}
	case []any:
		for _, x := range v {
			s, _ := x.(string)
			texts = append(texts, s)
		}
	}
	sleep(r, m.Embed)
	data := make([]any, len(texts))
	tokens := 0
	for i, t := range texts {
		vec := make([]float64, m.Dims)
		for _, word := range strings.Fields(strings.ToLower(t)) {
			tokens++
			wv := m.wordVec(word)
			for d, x := range wv {
				vec[d] += x
			}
		}
		var n float64
		for _, x := range vec {
			n += x * x
		}
		n = math.Sqrt(n)
		out := make([]float32, m.Dims)
		for d, x := range vec {
			if n > 0 {
				out[d] = float32(x / n)
			}
		}
		data[i] = map[string]any{"object": "embedding", "index": i, "embedding": out}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "model": in.Model, "data": data,
		"usage": map[string]int{"prompt_tokens": tokens, "total_tokens": tokens}})
}

// wordVec is a word's fixed pseudo-random direction, computed once per word.
func (m *mockModel) wordVec(word string) []float64 {
	if v, ok := m.words.Load(word); ok {
		return v.([]float64)
	}
	h := fnv.New64a()
	h.Write([]byte(word))
	s := h.Sum64()
	v := make([]float64, m.Dims)
	for d := range v {
		s = s*6364136223846793005 + 1442695040888963407
		v[d] = float64(int64(s>>33)%2001-1000) / 1000
	}
	if m.wordN.Add(1) > 200000 { // bound the cache: ~1.6 MB per 1000 words at 200 dims
		m.words.Clear()
		m.wordN.Store(0)
	}
	m.words.Store(word, v)
	return v
}

func (m *mockModel) bind(fs *flag.FlagSet) {
	fs.DurationVar(&m.TTFT, "mock-ttft", 40*time.Millisecond, "mock model: time to first token")
	fs.Float64Var(&m.TPS, "mock-tps", 250, "mock model: tokens per second after the first")
	fs.IntVar(&m.Tokens, "mock-tokens", 12, "mock model: tokens in an answer")
	fs.DurationVar(&m.Embed, "mock-embed", 10*time.Millisecond, "mock model: one embeddings call")
	fs.IntVar(&m.Dims, "mock-dims", 64, "mock model: embedding size")
}

func (m *mockModel) serve(addr string) (*http.Server, error) {
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", addr)
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: m.handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	return srv, nil
}

func mockMain(args []string) {
	fs := flag.NewFlagSet("mock", flag.ExitOnError)
	m := &mockModel{}
	m.bind(fs)
	addr := fs.String("addr", "127.0.0.1:19850", "listen address")
	_ = fs.Parse(args)
	if _, err := m.serve(*addr); err != nil {
		log.Fatal(err)
	}
	log.Printf("mock model on http://%s/v1 (ttft %s, %.0f tok/s, %d tokens, embeddings %s)", *addr, m.TTFT, m.TPS, m.Tokens, m.Embed)
	select {}
}
