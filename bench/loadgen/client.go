package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"time"
)

// client talks to Mercury's console API as one signed-in person.
type client struct {
	hc    *http.Client
	token string
}

func newHTTPClient() *http.Client {
	return &http.Client{Transport: &http.Transport{
		MaxIdleConns: 256, MaxIdleConnsPerHost: 128, IdleConnTimeout: 30 * time.Second, DisableCompression: true,
	}}
}

type apiError struct {
	Status int
	Body   string
}

func (e *apiError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.Status, e.Body) }

// call sends a JSON request and decodes the JSON answer into out (when not nil).
func (c *client) call(method, url string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(context.Background(), method, url, body)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	resp, err := c.hc.Do(req.WithContext(ctx))
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return &apiError{resp.StatusCode, strings.TrimSpace(string(data))}
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (c *client) upload(url, name string, content []byte) (map[string]any, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", name)
	_, _ = fw.Write(content)
	_ = mw.Close()
	req, _ := http.NewRequestWithContext(context.Background(), "POST", url, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return nil, &apiError{resp.StatusCode, string(data)}
	}
	var out map[string]any
	return out, json.Unmarshal(data, &out)
}

// fixture is what setup creates and the scenarios use.
type fixture struct {
	Token     string   `json:"-"`
	OrbitID   string   `json:"orbit_id"`
	ChatKeys  []string `json:"-"`
	FlowKeys  []string `json:"-"`
	LibraryID string   `json:"library_id"`
	AssistID  string   `json:"assistant_id"`
	FlowID    string   `json:"flow_id"`
	Docs      int      `json:"documents"`
	Passages  int      `json:"passages"`
	IndexedIn float64  `json:"indexed_seconds"`
}

func str(m map[string]any, path ...string) string {
	var cur any = m
	for _, p := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = mm[p]
	}
	s, _ := cur.(string)
	return s
}

// setup builds the benchmark orbit through the HTTP API on one replica:
// users, an orbit, a provider that points at the mock, a published assistant
// with service API keys, a library with documents (waits until indexed) and a
// published flow with its own keys.
func setup(base, mockURL string, keys int, logf func(string, ...any)) (*fixture, error) {
	c := &client{hc: newHTTPClient()}
	fx := &fixture{}
	// Two people sign up; the first owns the orbit. Sign-up is rate limited per IP.
	var sess map[string]any
	for i, who := range []string{"owner", "editor"} {
		var s map[string]any
		//nolint:gosec // synthetic account of the load test
		err := c.call("POST", base+"/api/v1/auth/register", map[string]string{
			"email": fmt.Sprintf("bench-%s-%d@example.test", who, time.Now().UnixNano()%1e9), "password": "bench-Load-pass-2026!",
			"name": "Bench " + who, "orbit_name": "bench-" + who}, &s)
		if err != nil {
			return nil, fmt.Errorf("register %s: %w", who, err)
		}
		if i == 0 {
			sess = s
		}
	}
	c.token = str(sess, "access_token")
	fx.Token = c.token
	var orbits struct {
		Data []struct{ ID string }
	}
	if err := c.call("GET", base+"/api/v1/orbits", nil, &orbits); err != nil || len(orbits.Data) == 0 {
		return nil, fmt.Errorf("list orbits: %w", err)
	}
	fx.OrbitID = orbits.Data[0].ID
	o := base + "/api/v1/orbits/" + fx.OrbitID
	logf("orbit %s", fx.OrbitID)

	var prov map[string]any
	if err := c.call("POST", o+"/providers", map[string]any{"kind": "openai_compatible", "name": "mock", "base_url": mockURL, "api_key": "mock-key"}, &prov); err != nil {
		return nil, fmt.Errorf("provider: %w", err)
	}
	credID := str(prov, "provider", "id")

	// Assistant, published, with keys.
	var a map[string]any
	if err := c.call("POST", o+"/assistants", map[string]string{"name": "Bench assistant"}, &a); err != nil {
		return nil, fmt.Errorf("assistant: %w", err)
	}
	fx.AssistID = str(a, "id")
	cfg := map[string]any{"prompt": "You are a benchmark assistant.", "credential_id": credID, "model": "mock-chat",
		"history_tokens": 2000, "knowledge": map[string]any{"libraries": []string{}}}
	if err := c.call("PUT", o+"/assistants/"+fx.AssistID, map[string]any{"name": "Bench assistant", "config": cfg}, nil); err != nil {
		return nil, fmt.Errorf("assistant config: %w", err)
	}
	if err := c.call("POST", o+"/assistants/"+fx.AssistID+"/publish", map[string]string{}, nil); err != nil {
		return nil, fmt.Errorf("assistant publish: %w", err)
	}
	for i := 0; i < keys; i++ {
		var k map[string]any
		if err := c.call("POST", o+"/assistants/"+fx.AssistID+"/api-keys", map[string]string{"name": fmt.Sprint("bench-", i)}, &k); err != nil {
			return nil, fmt.Errorf("assistant key: %w", err)
		}
		fx.ChatKeys = append(fx.ChatKeys, str(k, "secret"))
	}

	// Library with documents.
	var lib map[string]any
	if err := c.call("POST", o+"/libraries", map[string]any{"name": "Bench library", "credential_id": credID, "embedding_model": "mock-embed"}, &lib); err != nil {
		return nil, fmt.Errorf("library: %w", err)
	}
	fx.LibraryID = str(lib, "id")
	t0 := time.Now()
	for i, d := range benchDocuments() {
		if _, err := c.upload(o+"/libraries/"+fx.LibraryID+"/documents", fmt.Sprintf("doc-%02d.txt", i), d); err != nil {
			return nil, fmt.Errorf("upload: %w", err)
		}
		fx.Docs++
	}
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(300 * time.Millisecond) {
		var docs struct {
			Data []struct {
				Status   string
				Error    string
				Passages int
			}
		}
		if err := c.call("GET", o+"/libraries/"+fx.LibraryID+"/documents", nil, &docs); err != nil {
			return nil, err
		}
		ready, passages := 0, 0
		for _, d := range docs.Data {
			switch d.Status {
			case "ready":
				ready++
				passages += d.Passages
			case "failed", "error":
				return nil, fmt.Errorf("document failed: %s", d.Error)
			}
		}
		if ready == fx.Docs {
			fx.Passages = passages
			break
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("documents not indexed in 90 s (%d/%d ready); is a worker running?", ready, fx.Docs)
		}
	}
	fx.IndexedIn = time.Since(t0).Seconds()
	logf("library %s: %d documents, %d passages, indexed in %.1f s", fx.LibraryID, fx.Docs, fx.Passages, fx.IndexedIn)

	// Flow: start -> model -> end, published, with keys.
	var f map[string]any
	if err := c.call("POST", o+"/flows", map[string]any{"name": "Bench flow", "kind": "flow", "credential_id": credID, "model": "mock-chat", "locale": "en"}, &f); err != nil {
		return nil, fmt.Errorf("flow: %w", err)
	}
	fx.FlowID = str(f, "id")
	rev, _ := f["revision"].(float64)
	node := func(id, typ, title string, x float64, data any) map[string]any {
		return map[string]any{"id": id, "type": typ, "title": title, "position": map[string]float64{"x": x, "y": 80}, "data": data}
	}
	graph := map[string]any{
		"nodes": []any{
			node("start", "start", "Start", 0, map[string]any{"inputs": []any{map[string]any{"name": "text", "label": "Text", "type": "paragraph", "required": true}}}),
			node("llm", "llm", "Model", 320, map[string]any{"credential_id": credID, "model": "mock-chat", "prompt": "{{start.text}}", "output": "text", "fields": []any{}}),
			node("end", "end", "End", 640, map[string]any{"outputs": []any{map[string]string{"name": "result", "value": "{{llm.text}}"}}}),
		},
		"edges": []any{map[string]string{"id": "e1", "source": "start", "target": "llm"}, map[string]string{"id": "e2", "source": "llm", "target": "end"}},
		"notes": []any{},
	}
	if err := c.call("PATCH", o+"/flows/"+fx.FlowID, map[string]any{"graph": graph, "revision": int(rev)}, nil); err != nil {
		return nil, fmt.Errorf("flow save: %w", err)
	}
	if err := c.call("POST", o+"/flows/"+fx.FlowID+"/publish", map[string]string{}, nil); err != nil {
		return nil, fmt.Errorf("flow publish: %w", err)
	}
	for i := 0; i < keys; i++ {
		var k map[string]any
		if err := c.call("POST", o+"/flows/"+fx.FlowID+"/api-keys", map[string]string{"name": fmt.Sprint("bench-", i)}, &k); err != nil {
			return nil, fmt.Errorf("flow key: %w", err)
		}
		fx.FlowKeys = append(fx.FlowKeys, str(k, "secret"))
	}
	logf("assistant %s and flow %s published, %d+%d service keys", fx.AssistID, fx.FlowID, len(fx.ChatKeys), len(fx.FlowKeys))
	return fx, nil
}

var vocab = strings.Fields(`river mountain engine contract invoice shipping warranty battery network cluster storage backup
	compiler kernel thread buffer packet router gateway cache index query schema record ledger payment refund tariff
	customer manager account policy report audit budget forecast supplier warehouse pallet freight customs invoice
	клиент договор оплата возврат доставка склад накладная тариф отчёт аудит бюджет поставщик гарантия обновление
	сервер кластер хранилище резерв пароль доступ роль журнал событие очередь задача расписание уведомление`)

// benchDocuments makes a few plain-text documents, each about 3 KB with its own themes.
func benchDocuments() [][]byte {
	var docs [][]byte
	seed := uint64(7)
	next := func() uint64 { seed = seed*6364136223846793005 + 1442695040888963407; return seed >> 33 }
	for d := 0; d < 8; d++ {
		var b strings.Builder
		for p := 0; p < 12; p++ {
			fmt.Fprintf(&b, "Section %d.%d\n", d+1, p+1)
			for s := 0; s < 4; s++ {
				for w := 0; w < 14; w++ {
					b.WriteString(vocab[(int(next())+d*7)%len(vocab)]) //nolint:gosec // bench helper: the value is bounded by the modulus or slice length
					b.WriteByte(' ')
				}
				b.WriteString(". ")
			}
			b.WriteString("\n\n")
		}
		docs = append(docs, []byte(b.String()))
	}
	return docs
}
