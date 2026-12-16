package httpapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// echoLLM is an OpenAI-compatible server that answers "echo: <last user message>"
// and remembers the last request.
type echoLLM struct {
	*httptest.Server
	mu   sync.Mutex
	last map[string]any
	// hold, when set, makes every completion wait until it is closed or the caller leaves.
	hold chan struct{}
}

func newEchoLLM(t *testing.T) *echoLLM {
	f := &echoLLM{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-test-000000" {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":{"message":"Incorrect API key provided"}}`)
			return
		}
		if r.URL.Path == "/models" {
			fmt.Fprint(w, `{"data":[{"id":"tiny"}]}`)
			return
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.last = body
		f.mu.Unlock()
		f.mu.Lock()
		hold := f.hold
		f.mu.Unlock()
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		msgs := body["messages"].([]any)
		q := msgs[len(msgs)-1].(map[string]any)["content"].(string)
		for _, part := range []string{"echo: ", q} {
			b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": part}}}})
			fmt.Fprintf(w, "data: %s\n\n", b)
		}
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *echoLLM) lastUser() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	msgs, _ := f.last["messages"].([]any)
	if len(msgs) == 0 {
		return ""
	}
	return msgs[len(msgs)-1].(map[string]any)["content"].(string)
}

// textGenApp makes a published, public text generator with a key.
func textGenApp(t *testing.T, e *env, llm *echoLLM) (tok, orbit, id, code, key string) {
	t.Helper()
	tok, orbit = e.signUp(t, "ann@example.com")
	_, body := e.do(t, "POST", orbit+"/providers", tok, map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "sk-test-000000"})
	cred := body["provider"].(map[string]any)["id"]
	resp, body := e.do(t, "POST", orbit+"/text-generators", tok, map[string]string{"name": "Slogans", "description": "Short slogans", "icon": "✍"})
	if resp.StatusCode != 201 {
		t.Fatalf("create: %d %v", resp.StatusCode, body)
	}
	id = body["id"].(string)
	resp, body = e.do(t, "PUT", orbit+"/assistants/"+id, tok, map[string]any{"name": "Slogans", "config": map[string]any{
		"prompt":        "Write a slogan for {{product}} in a {{tone}} tone.",
		"credential_id": cred, "model": "tiny",
		"variables": []map[string]any{
			{"name": "product", "label": "Product", "required": true},
			{"name": "tone", "type": "select", "options": []string{"fun", "serious"}, "default": "fun"},
		},
		"completion": map[string]any{"main_variable": "product"},
	}})
	if resp.StatusCode != 200 {
		t.Fatalf("update: %d %v", resp.StatusCode, body)
	}
	if resp, body = e.do(t, "POST", orbit+"/assistants/"+id+"/publish", tok, nil); resp.StatusCode != 200 {
		t.Fatalf("publish: %d %v", resp.StatusCode, body)
	}
	_, body = e.do(t, "PUT", orbit+"/assistants/"+id+"/public", tok, map[string]any{"enabled": true})
	code = body["public"].(map[string]any)["code"].(string)
	_, body = e.do(t, "POST", orbit+"/assistants/"+id+"/api-keys", tok, map[string]string{"name": "Backend"})
	return tok, orbit, id, code, body["secret"].(string)
}

func TestTextGeneratorOverHTTP(t *testing.T) {
	e := newEnv(t)
	llm := newEchoLLM(t)
	tok, orbit, id, code, key := textGenApp(t, e, llm)
	e.do(t, "POST", orbit+"/assistants", tok, map[string]string{"name": "Plain chat"})

	// Lists: the kind filter and the dedicated list.
	_, b := e.do(t, "GET", orbit+"/assistants?kind=completion", tok, nil)
	if got := b["data"].([]any); len(got) != 1 || got[0].(map[string]any)["id"] != id {
		t.Fatalf("kind=completion: %v", b)
	}
	_, b = e.do(t, "GET", orbit+"/assistants?kind=assistant", tok, nil)
	if got := b["data"].([]any); len(got) != 1 || got[0].(map[string]any)["name"] != "Plain chat" {
		t.Fatalf("kind=assistant: %v", b)
	}
	_, b = e.do(t, "GET", orbit+"/text-generators", tok, nil)
	if got := b["data"].([]any); len(got) != 1 {
		t.Fatalf("text generators: %v", b)
	}
	_, b = e.do(t, "GET", orbit+"/agents", tok, nil)
	if got := b["data"].([]any); len(got) != 0 {
		t.Fatalf("a text generator is not an agent: %v", b)
	}

	// Console run: a stream.
	resp, raw := rawPost(t, e, orbit+"/assistants/"+id+"/completion", "application/json", []byte(`{"inputs":{"product":"tea"}}`), "Authorization", "Bearer "+tok)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("console run: %d %s", resp.StatusCode, raw)
	}
	ev := readSSEBytes(t, raw)
	if len(ev) < 4 || ev[0][0] != "start" || ev[len(ev)-1][0] != "message_end" {
		t.Fatalf("events: %v", ev)
	}
	var text string
	for _, x := range ev {
		if x[0] == "message" {
			var d struct{ Delta string }
			json.Unmarshal([]byte(x[1]), &d)
			text += d.Delta
		}
	}
	if text != "echo: Write a slogan for tea in a fun tone." || llm.lastUser() != "Write a slogan for tea in a fun tone." {
		t.Fatalf("streamed %q, sent %q", text, llm.lastUser())
	}
	// A missing required field is a plain error before the stream opens.
	resp, b = e.do(t, "POST", orbit+"/assistants/"+id+"/completion", tok, map[string]any{"inputs": map[string]any{}})
	if resp.StatusCode != 422 || errCode(b) != "missing_variable" {
		t.Fatalf("missing: %d %v", resp.StatusCode, b)
	}
	// A chat assistant is not a text generator.
	_, list := e.do(t, "GET", orbit+"/assistants?kind=assistant", tok, nil)
	plain := list["data"].([]any)[0].(map[string]any)["id"].(string)
	if resp, b = e.do(t, "POST", orbit+"/assistants/"+plain+"/completion", tok, map[string]any{"stream": false}); resp.StatusCode != 422 {
		t.Fatalf("chat assistant: %d %v", resp.StatusCode, b)
	}

	// The public page says what it is, and runs one request at a time.
	resp, b = e.do(t, "GET", "/api/v1/public/"+code, "", nil)
	if resp.StatusCode != 200 || b["mode"] != "completion" || b["main_variable"] != "product" || b["batch_limit"].(float64) != 200 || len(b["variable_specs"].([]any)) != 2 {
		t.Fatalf("page info: %d %v", resp.StatusCode, b)
	}
	if _, leaked := b["prompt"]; leaked {
		t.Fatal("the prompt template must stay private")
	}
	resp, b = e.do(t, "POST", "/api/v1/public/"+code+"/completion", "", map[string]any{"inputs": map[string]any{"product": "coffee", "tone": "serious"}, "stream": false})
	if resp.StatusCode != 200 || b["status"] != "done" || b["answer"] != "echo: Write a slogan for coffee in a serious tone." {
		t.Fatalf("public run: %d %v", resp.StatusCode, b)
	}
	if _, leaked := b["usage"]; leaked {
		t.Fatalf("a visitor does not see usage: %v", b)
	}
	msgID := b["message_id"].(string)

	// Rate it (the page's own feedback endpoint), then ask for another version.
	if resp, _ = e.do(t, "POST", "/api/v1/public/"+code+"/feedback", "", map[string]any{"target_id": msgID, "rating": 1}); resp.StatusCode != 204 {
		t.Fatalf("rate: %d", resp.StatusCode)
	}
	resp, b = e.do(t, "POST", "/api/v1/public/"+code+"/completion", "", map[string]any{"inputs": map[string]any{"product": "coffee", "tone": "serious"}, "variation_of": msgID, "stream": false})
	if resp.StatusCode != 200 || !strings.Contains(llm.lastUser(), "<earlier_result>\necho: Write a slogan for coffee") {
		t.Fatalf("variation: %d %v\n%s", resp.StatusCode, b, llm.lastUser())
	}
	if resp, b = e.do(t, "POST", "/api/v1/public/"+code+"/completion", "", map[string]any{"inputs": map[string]any{"product": "x"}, "variation_of": "nope", "stream": false}); resp.StatusCode != 404 {
		t.Fatalf("variation of nothing: %d %v", resp.StatusCode, b)
	}
	// ... and the rating and the source are in the app's logs.
	_, b = e.do(t, "GET", orbit+"/insights/logs?app="+id+"&source=web&rating=like", tok, nil)
	logs := b["data"].([]any)
	if len(logs) != 1 || !strings.Contains(logs[0].(map[string]any)["query"].(string), "product: coffee") {
		t.Fatalf("logs: %v", b)
	}
	_, b = e.do(t, "GET", orbit+"/insights/stats?app="+id, tok, nil)
	if b["totals"].(map[string]any)["messages"].(float64) < 3 {
		t.Fatalf("stats: %v", b["totals"])
	}

	// The Service API: blocking and streaming, with or without a named user.
	resp, b = e.do(t, "POST", "/api/v1/service/completion", "mk-nope", map[string]any{"inputs": map[string]any{"product": "x"}})
	if resp.StatusCode != 401 {
		t.Fatalf("bad key: %d", resp.StatusCode)
	}
	resp, b = e.do(t, "POST", "/api/v1/service/completion", key, map[string]any{"inputs": map[string]any{"product": "ink"}, "stream": false})
	if resp.StatusCode != 200 || b["answer"] != "echo: Write a slogan for ink in a fun tone." || b["usage"] == nil {
		t.Fatalf("service blocking: %d %v", resp.StatusCode, b)
	}
	resp, raw = rawPost(t, e, "/api/v1/service/completion", "application/json", []byte(`{"inputs":{"product":"ink","tone":"serious"},"user":"u1"}`), "Authorization", "Bearer "+key)
	if ev = readSSEBytes(t, raw); resp.StatusCode != 200 || len(ev) < 4 || ev[len(ev)-1][0] != "message_end" {
		t.Fatalf("service stream: %d %v", resp.StatusCode, ev)
	}
	resp, b = e.do(t, "POST", "/api/v1/service/completion", key, map[string]any{"inputs": map[string]any{"tone": "fun"}, "stream": false})
	if resp.StatusCode != 422 || errCode(b) != "missing_variable" {
		t.Fatalf("service missing: %d %v", resp.StatusCode, b)
	}
	_, b = e.do(t, "GET", "/api/v1/service/app", key, nil)
	if b["mode"] != "completion" {
		t.Fatalf("service app: %v", b)
	}
	// Numbers in JSON are accepted for number fields.
	if got := stringInputs(map[string]any{"n": 3.0, "f": 1.5, "b": true, "z": nil, "s": "x"}); got["n"] != "3" || got["f"] != "1.5" || got["b"] != "true" || got["s"] != "x" || got["z"] != "" {
		t.Fatalf("stringInputs: %v", got)
	}
}

func TestTextGeneratorMCP(t *testing.T) {
	e := newEnv(t)
	llm := newEchoLLM(t)
	_, _, _, code, key := textGenApp(t, e, llm)
	rpc := func(path string, auth []string, method, params string) map[string]any {
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`, method, params)
		_, raw := rawPost(t, e, path, "application/json", []byte(body), auth...)
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s: %s", method, raw)
		}
		return out
	}
	for name, c := range map[string]struct {
		path string
		auth []string
	}{"key": {"/mcp", []string{"Authorization", "Bearer " + key}}, "public link": {"/mcp/" + code, nil}} {
		list := rpc(c.path, c.auth, "tools/list", `{}`)
		tools := list["result"].(map[string]any)["tools"].([]any)
		if len(tools) != 1 {
			t.Fatalf("%s tools: %v", name, list)
		}
		tool := tools[0].(map[string]any)
		schema := tool["inputSchema"].(map[string]any)
		props := schema["properties"].(map[string]any)
		if tool["name"] != "generate" || props["product"] == nil || props["query"] != nil || props["tone"].(map[string]any)["enum"] == nil {
			t.Fatalf("%s tool: %v", name, tool)
		}
		if req := schema["required"].([]any); len(req) != 1 || req[0] != "product" {
			t.Fatalf("%s required: %v", name, req)
		}
		res := rpc(c.path, c.auth, "tools/call", `{"name":"generate","arguments":{"product":"tea","tone":"serious"}}`)["result"].(map[string]any)
		text := res["content"].([]any)[0].(map[string]any)["text"]
		if res["isError"] != nil || text != "echo: Write a slogan for tea in a serious tone." {
			t.Fatalf("%s call: %v", name, res)
		}
		bad := rpc(c.path, c.auth, "tools/call", `{"name":"generate","arguments":{"tone":"fun"}}`)["result"].(map[string]any)
		if bad["isError"] != true || bad["structuredContent"].(map[string]any)["field"] != "product" {
			t.Fatalf("%s missing field: %v", name, bad)
		}
		if wrong := rpc(c.path, c.auth, "tools/call", `{"name":"ask","arguments":{"query":"hi"}}`); wrong["error"] == nil {
			t.Fatalf("%s: the chat tool exists on a text generator: %v", name, wrong)
		}
	}
}

func TestTextGeneratorBatchOverHTTP(t *testing.T) {
	e := newEnv(t)
	llm := newEchoLLM(t)
	_, _, _, code, _ := textGenApp(t, e, llm)
	base := "/api/v1/public/" + code + "/completion"
	post := func(path string, body any) (*http.Response, map[string]any) {
		return e.do(t, "POST", base+path, "", body)
	}

	// The template to fill in.
	req, _ := http.NewRequest("GET", e.srv.URL+base+"/template.csv", nil)
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var tpl strings.Builder
	buf := make([]byte, 512)
	n, _ := resp.Body.Read(buf)
	resp.Body.Close()
	tpl.Write(buf[:n])
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") || !strings.Contains(tpl.String(), "product,tone") {
		t.Fatalf("template: %d %q", resp.StatusCode, tpl.String())
	}

	// Bad files are refused, each with its reason.
	for name, c := range map[string]struct{ file, csv, reason string }{
		"empty":      {"a.csv", "", "empty"},
		"no columns": {"a.csv", "foo\n1\n", "no_columns"},
		"missing":    {"a.csv", "tone\nfun\n", "missing_column"},
		"quote":      {"a.csv", "product\n\"x\n", "bad_csv"},
		"too many":   {"a.csv", "product\n" + strings.Repeat("p\n", 201), "too_many_rows"},
		"not a csv":  {"a.csv", "MZ\x90\x00\x03\x00\x00\x00\x04\x00\x00\x00\xff\xff", "file_rejected"},
		"program":    {"run.exe", "product\ntea\n", "file_rejected"},
	} {
		resp, b := post("/batches", map[string]any{"file_name": c.file, "csv": c.csv})
		em := errBody(b)
		got := ""
		if em != nil {
			got, _ = em["reason"].(string)
			if em["code"] == "file_rejected" {
				got = "file_rejected"
			}
		}
		if resp.StatusCode != 422 || got != c.reason {
			t.Errorf("%s: %d %v", name, resp.StatusCode, b)
		}
	}
	if _, b := e.do(t, "GET", base+"/batches", "", nil); len(b["data"].([]any)) != 0 {
		t.Fatalf("refused files left batches: %v", b)
	}

	// A good batch runs in the background; progress is polled.
	resp, b := post("/batches", map[string]any{"file_name": "leads.csv", "csv": "Product;tone\ntea;serious\ncoffee;\nmilk;sad\n"})
	if resp.StatusCode != 201 || b["total"].(float64) != 3 || b["status"] != "running" {
		t.Fatalf("start: %d %v", resp.StatusCode, b)
	}
	id := b["id"].(string)
	var done map[string]any
	for i := 0; i < 200; i++ {
		_, done = e.do(t, "GET", base+"/batches/"+id, "", nil)
		if done["status"] != "running" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if done["status"] != "done" || done["done"].(float64) != 3 || done["failed"].(float64) != 1 {
		t.Fatalf("progress: %v", done)
	}
	rows := done["rows"].([]any)
	if rows[0].(map[string]any)["answer"] != "echo: Write a slogan for tea in a serious tone." || rows[2].(map[string]any)["status"] != "failed" {
		t.Fatalf("rows: %v", rows)
	}

	// Results as CSV.
	req, _ = http.NewRequest("GET", e.srv.URL+base+"/batches/"+id+"/results.csv", nil)
	resp, err = e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	all := make([]byte, 4096)
	n, _ = resp.Body.Read(all)
	resp.Body.Close()
	out := string(all[:n])
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Disposition"), `leads-results.csv`) ||
		!strings.Contains(out, "product,tone,result,status,error") || !strings.Contains(out, "tea,serious,echo: Write a slogan for tea in a serious tone.,done,") ||
		!strings.Contains(out, "milk,sad,,failed,") {
		t.Fatalf("results: %d\n%s", resp.StatusCode, out)
	}
	_, b = e.do(t, "GET", base+"/batches", "", nil)
	if len(b["data"].([]any)) != 1 || b["limits"].(map[string]any)["rows"].(float64) != 200 {
		t.Fatalf("list: %v", b)
	}

	// Another browser sees nothing of it, and cannot stop it.
	other := newEnvClient(e)
	if resp, _ = other.do(t, "GET", base+"/batches/"+id, "", nil); resp.StatusCode != 404 {
		t.Fatalf("stranger reads batch: %d", resp.StatusCode)
	}
	if resp, _ = other.do(t, "POST", base+"/batches/"+id+"/stop", "", nil); resp.StatusCode != 404 {
		t.Fatalf("stranger stops batch: %d", resp.StatusCode)
	}
	if resp, _ = e.do(t, "POST", base+"/batches/"+id+"/stop", "", nil); resp.StatusCode != 204 {
		t.Fatalf("stop: %d", resp.StatusCode)
	}
}

// newEnvClient is the same server seen by another browser (its own cookies).
func newEnvClient(e *env) *env {
	c := *e.client
	c.Jar = nil
	return &env{srv: e.srv, client: &c, bus: e.bus, db: e.db}
}

func TestTextGeneratorAccessPointsAreGuarded(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.TrustProxy = true })
	llm := newEchoLLM(t)
	tok, orbit, id, code, key := textGenApp(t, e, llm)
	pid := createPolicy(t, e, orbit, tok, "Office", "203.0.113.0/24")
	for _, pt := range []string{"web", "api", "mcp"} {
		setPoint(t, e, orbit, id, pt, tok, pid)
	}
	out := []string{"X-Forwarded-For", "198.51.100.1"}
	in := []string{"X-Forwarded-For", "203.0.113.5"}
	run := map[string]any{"inputs": map[string]any{"product": "tea"}, "stream": false}

	if resp, b := e.do(t, "POST", "/api/v1/public/"+code+"/completion", "", run, out...); resp.StatusCode != 403 || errCode(b) != "ip_not_allowed" {
		t.Fatalf("page run from outside: %d %v", resp.StatusCode, b)
	}
	if resp, _ := e.do(t, "POST", "/api/v1/public/"+code+"/completion", "", run, in...); resp.StatusCode != 200 {
		t.Fatalf("page run from inside: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", "/api/v1/public/"+code+"/completion/batches", "", map[string]any{"csv": "product\na\n"}, out...); resp.StatusCode != 403 {
		t.Fatalf("batch from outside: %d", resp.StatusCode)
	}
	if resp, b := e.do(t, "POST", "/api/v1/service/completion", key, run, out...); resp.StatusCode != 403 || errCode(b) != "ip_not_allowed" {
		t.Fatalf("Service API from outside: %d %v", resp.StatusCode, b)
	}
	// The Service API's batch routes are on the same access point.
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/v1/service/completion/batches"}, {"GET", "/api/v1/service/completion/batches"},
		{"GET", "/api/v1/service/completion/batches/x"}, {"GET", "/api/v1/service/completion/batches/x/results.csv"},
		{"POST", "/api/v1/service/completion/batches/x/stop"}, {"POST", "/api/v1/service/completion/batches/x/resume"},
		{"GET", "/api/v1/service/completion/template.csv"},
	} {
		var body any
		if c.method == "POST" {
			body = map[string]any{"csv": "product\na\n"}
		}
		if resp, b := e.do(t, c.method, c.path, key, body, out...); resp.StatusCode != 403 || errCode(b) != "ip_not_allowed" {
			t.Fatalf("%s %s from outside: %d %v", c.method, c.path, resp.StatusCode, b)
		}
	}
	if resp, b := e.do(t, "POST", "/api/v1/service/completion/batches", key, map[string]any{"file_name": "a.csv", "csv": "product\ntea\n"}, in...); resp.StatusCode != 201 {
		t.Fatalf("Service API batch from inside: %d %v", resp.StatusCode, b)
	}
	if resp, _ := e.do(t, "POST", "/api/v1/service/completion", key, run, in...); resp.StatusCode != 200 {
		t.Fatalf("Service API from inside: %d", resp.StatusCode)
	}
}

func TestTextGeneratorRoles(t *testing.T) {
	e := newEnv(t)
	llm := newEchoLLM(t)
	tok, orbit, id, _, _ := textGenApp(t, e, llm)
	viewer := e.member(t, tok, orbit, "vi@example.com", "viewer")

	// A viewer may look and try the form, not create.
	if resp, _ := e.do(t, "GET", orbit+"/text-generators", viewer, nil); resp.StatusCode != 200 {
		t.Fatalf("viewer list: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", orbit+"/text-generators", viewer, map[string]string{"name": "x"}); resp.StatusCode != 403 {
		t.Fatalf("viewer create: %d", resp.StatusCode)
	}
	resp, b := e.do(t, "POST", orbit+"/assistants/"+id+"/completion", viewer, map[string]any{"inputs": map[string]any{"product": "tea"}, "stream": false})
	if resp.StatusCode != 200 || b["status"] != "done" {
		t.Fatalf("viewer run: %d %v", resp.StatusCode, b)
	}
	if resp, _ = e.do(t, "POST", orbit+"/text-generators", "", map[string]string{"name": "x"}); resp.StatusCode != 401 {
		t.Fatalf("anonymous create: %d", resp.StatusCode)
	}
}

// ---- batches in the console and the Service API ----

// waitHTTPBatch polls a batch until it leaves "running".
func waitHTTPBatch(t *testing.T, e *env, path, tok string) map[string]any {
	t.Helper()
	var b map[string]any
	for i := 0; i < 200; i++ {
		_, b = e.do(t, "GET", path, tok, nil)
		if b["status"] != "running" {
			return b
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("batch still running: %v", b)
	return nil
}

// textBody gets a body as text (CSV downloads).
func textBody(t *testing.T, e *env, path, tok string) (int, string, http.Header) {
	t.Helper()
	return e.getRaw(t, path, tok)
}

func TestConsoleBatchesOverHTTP(t *testing.T) {
	e := newEnv(t)
	llm := newEchoLLM(t)
	tok, orbit, id, _, _ := textGenApp(t, e, llm)
	viewer := e.member(t, tok, orbit, "vi@example.com", "viewer")
	editor := e.member(t, tok, orbit, "ed@example.com", "editor")
	base := orbit + "/assistants/" + id + "/completion"

	// Roles: a viewer and a stranger see nothing of it; editors and above run batches.
	for _, c := range []struct{ method, path string }{
		{"GET", "/template.csv"}, {"GET", "/batches"}, {"POST", "/batches"}, {"GET", "/batches/x"},
		{"GET", "/batches/x/results.csv"}, {"POST", "/batches/x/stop"}, {"POST", "/batches/x/resume"},
	} {
		var body any
		if c.method == "POST" {
			body = map[string]any{"csv": "product\na\n"}
		}
		if resp, _ := e.do(t, c.method, base+c.path, viewer, body); resp.StatusCode != 403 {
			t.Fatalf("viewer %s %s: %d", c.method, c.path, resp.StatusCode)
		}
		if resp, _ := e.do(t, c.method, base+c.path, "", body); resp.StatusCode != 401 {
			t.Fatalf("anonymous %s %s: %d", c.method, c.path, resp.StatusCode)
		}
	}

	// The template to fill in follows the draft's form.
	status, tpl, hdr := textBody(t, e, base+"/template.csv", editor)
	if status != 200 || !strings.Contains(tpl, "product,tone") || !strings.HasPrefix(hdr.Get("Content-Disposition"), "attachment") {
		t.Fatalf("template: %d %q", status, tpl)
	}

	// Bad files are refused with their reasons, like on the public page.
	for name, c := range map[string]struct{ file, csv, reason string }{
		"empty":     {"a.csv", "", "empty"},
		"no column": {"a.csv", "foo\n1\n", "no_columns"},
		"too many":  {"a.csv", "product\n" + strings.Repeat("p\n", 201), "too_many_rows"},
		"too large": {"a.csv", "product\n" + strings.Repeat("x", 513<<10), "file_rejected"},
		"not a csv": {"a.csv", "MZ\x90\x00\x03\x00\x00\x00\x04\x00\x00\x00\xff\xff", "file_rejected"},
		"program":   {"run.exe", "product\ntea\n", "file_rejected"},
	} {
		resp, b := e.do(t, "POST", base+"/batches", editor, map[string]any{"file_name": c.file, "csv": c.csv})
		em := errBody(b)
		got, _ := em["reason"].(string)
		if em["code"] == "file_rejected" {
			got = "file_rejected"
		}
		if resp.StatusCode != 422 || got != c.reason {
			t.Errorf("%s: %d %v", name, resp.StatusCode, b)
		}
	}
	if _, b := e.do(t, "GET", base+"/batches", editor, nil); len(b["data"].([]any)) != 0 || b["limits"].(map[string]any)["rows"].(float64) != 200 {
		t.Fatalf("refused files left batches: %v", b)
	}

	// The batch runs the DRAFT, not the published version.
	_, cur := e.do(t, "GET", orbit+"/assistants/"+id, tok, nil)
	cfg := cur["config"].(map[string]any)
	cfg["prompt"], cfg["variables"] = "DRAFT slogan for {{product}}", []map[string]any{{"name": "product", "required": true}}
	resp, b := e.do(t, "PUT", orbit+"/assistants/"+id, tok, map[string]any{"name": "Slogans", "config": cfg})
	if resp.StatusCode != 200 {
		t.Fatalf("draft: %d %v", resp.StatusCode, b)
	}
	resp, b = e.do(t, "POST", base+"/batches", editor, map[string]any{"file_name": "leads.csv", "csv": "product\ntea\ncoffee\n"})
	if resp.StatusCode != 201 || b["total"].(float64) != 2 || b["status"] != "running" {
		t.Fatalf("start: %d %v", resp.StatusCode, b)
	}
	bid := b["id"].(string)
	done := waitHTTPBatch(t, e, base+"/batches/"+bid, editor)
	if done["status"] != "done" || done["done"].(float64) != 2 || done["rows"].([]any)[0].(map[string]any)["answer"] != "echo: DRAFT slogan for tea" {
		t.Fatalf("progress: %v", done)
	}
	status, csv, hdr := textBody(t, e, base+"/batches/"+bid+"/results.csv", editor)
	if status != 200 || !strings.Contains(hdr.Get("Content-Disposition"), "leads-results.csv") || !strings.Contains(csv, "tea,echo: DRAFT slogan for tea,done,") {
		t.Fatalf("results: %d %s", status, csv)
	}

	// The logs mark the runs as console runs.
	var src string
	e.db.R.QueryRow(`SELECT source FROM completion_batches WHERE id = ?`, bid).Scan(&src)
	var n int
	e.db.R.QueryRow(`SELECT COUNT(*) FROM conversations WHERE assistant_id = ? AND source = 'console' AND account_id = ?`, id, e.accountID(t, editor)).Scan(&n)
	if src != "console" || n != 2 {
		t.Fatalf("source %q, console conversations %d", src, n)
	}

	// Batches are the member's own: the owner does not see the editor's.
	if resp, _ := e.do(t, "GET", base+"/batches/"+bid, tok, nil); resp.StatusCode != 404 {
		t.Fatalf("another member reads the batch: %d", resp.StatusCode)
	}
	if _, b := e.do(t, "GET", base+"/batches", tok, nil); len(b["data"].([]any)) != 0 {
		t.Fatalf("another member lists it: %v", b)
	}

	// A batch cut off by a restart is shown as interrupted and "run the rest" runs only what is left.
	me := e.accountID(t, editor)
	now := time.Now().UnixMilli()
	e.db.W.Exec(`INSERT INTO completion_batches(id, orbit_id, assistant_id, end_user, source, file_name, status, total, done, failed, columns_json, created_at)
		VALUES ('cut', ?, ?, ?, 'console', 'cut.csv', 'running', 3, 1, 0, '["product"]', ?)`, strings.TrimPrefix(orbit, "/api/v1/orbits/"), id, "a:"+me, now)
	e.db.W.Exec(`INSERT INTO completion_batch_rows(batch_id, idx, inputs_json, status, answer) VALUES
		('cut', 0, '{"product":"a"}', 'done', 'old answer'), ('cut', 1, '{"product":"b"}', 'pending', ''), ('cut', 2, '{"product":"c"}', 'running', '')`)
	_, b = e.do(t, "GET", base+"/batches/cut", editor, nil)
	if b["status"] != "interrupted" {
		t.Fatalf("interrupted: %v", b)
	}
	if resp, _ := e.do(t, "POST", base+"/batches/"+bid+"/resume", editor, nil); resp.StatusCode != 409 {
		t.Fatalf("resume a finished batch: %d", resp.StatusCode)
	}
	resp, b = e.do(t, "POST", base+"/batches/cut/resume", editor, nil)
	if resp.StatusCode != 200 || b["status"] != "running" {
		t.Fatalf("resume: %d %v", resp.StatusCode, b)
	}
	done = waitHTTPBatch(t, e, base+"/batches/cut", editor)
	rows := done["rows"].([]any)
	if done["status"] != "done" || done["done"].(float64) != 3 || rows[0].(map[string]any)["answer"] != "old answer" ||
		rows[1].(map[string]any)["answer"] != "echo: DRAFT slogan for b" || rows[2].(map[string]any)["answer"] != "echo: DRAFT slogan for c" {
		t.Fatalf("resumed: %v", done)
	}

	// Stop: a slow model, a batch in progress.
	gate := make(chan struct{})
	llm.mu.Lock()
	llm.hold = gate
	llm.mu.Unlock()
	resp, b = e.do(t, "POST", base+"/batches", editor, map[string]any{"csv": "product\na\nb\nc\nd\ne\nf\n"})
	if resp.StatusCode != 201 {
		t.Fatalf("slow start: %d %v", resp.StatusCode, b)
	}
	slow := b["id"].(string)
	// One at a time per member.
	if resp, b := e.do(t, "POST", base+"/batches", editor, map[string]any{"csv": "product\na\n"}); resp.StatusCode != 409 || errCode(b) != "batch_running" {
		t.Fatalf("second batch: %d %v", resp.StatusCode, b)
	}
	if resp, _ := e.do(t, "POST", base+"/batches/"+slow+"/stop", editor, nil); resp.StatusCode != 204 {
		t.Fatalf("stop: %d", resp.StatusCode)
	}
	close(gate)
	if st := waitHTTPBatch(t, e, base+"/batches/"+slow, editor); st["status"] != "stopped" {
		t.Fatalf("stopped: %v", st)
	}
	resp, b = e.do(t, "POST", base+"/batches/"+slow+"/resume", editor, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("resume after stop: %d %v", resp.StatusCode, b)
	}
	if st := waitHTTPBatch(t, e, base+"/batches/"+slow, editor); st["status"] != "done" || st["done"].(float64) != 6 {
		t.Fatalf("after resume: %v", st)
	}
}

func TestConsoleBatchOfAnotherKindIsRefused(t *testing.T) {
	e := newEnv(t)
	tok, orbit := e.signUp(t, "ann@example.com")
	_, b := e.do(t, "POST", orbit+"/assistants", tok, map[string]string{"name": "Chat"})
	resp, b := e.do(t, "POST", orbit+"/assistants/"+b["id"].(string)+"/completion/batches", tok, map[string]any{"csv": "a\n1\n"})
	if resp.StatusCode != 422 {
		t.Fatalf("batch of a chat assistant: %d %v", resp.StatusCode, b)
	}
}

func TestServiceBatchesOverHTTP(t *testing.T) {
	e := newEnv(t)
	llm := newEchoLLM(t)
	tok, orbit, id, _, key := textGenApp(t, e, llm)
	const svc = "/api/v1/service/completion"

	// A key is needed; a wrong one is refused.
	if resp, _ := e.do(t, "GET", svc+"/batches", "", nil); resp.StatusCode != 401 {
		t.Fatalf("no key: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", svc+"/batches", "mk-wrong", map[string]any{"csv": "product\na\n"}); resp.StatusCode != 401 {
		t.Fatalf("wrong key: %d", resp.StatusCode)
	}
	status, tpl, _ := e.getRaw(t, svc+"/template.csv", key)
	if status != 200 || !strings.Contains(tpl, "product,tone") {
		t.Fatalf("template: %d %q", status, tpl)
	}

	// The three body forms.
	post := func(ctype string, body []byte, query string) (int, map[string]any) {
		resp, raw := rawPost(t, e, svc+"/batches"+query, ctype, body, "Authorization", "Bearer "+key)
		var out map[string]any
		json.Unmarshal(raw, &out)
		return resp.StatusCode, out
	}
	waitSvc := func(id, user string) map[string]any {
		return waitHTTPBatch(t, e, svc+"/batches/"+id+"?user="+user, key)
	}
	code, b := post("text/csv", []byte("product,tone\ntea,serious\n"), "?user=u1&file_name=raw.csv")
	if code != 201 || b["file_name"] != "raw.csv" || b["total"].(float64) != 1 {
		t.Fatalf("text/csv: %d %v", code, b)
	}
	raw := waitSvc(b["id"].(string), "u1")
	if raw["status"] != "done" || raw["rows"].([]any)[0].(map[string]any)["answer"] != "echo: Write a slogan for tea in a serious tone." {
		t.Fatalf("raw batch: %v", raw)
	}

	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	fw, _ := mw.CreateFormFile("file", "form.csv")
	io.WriteString(fw, "product\ncoffee\nmilk\n")
	mw.WriteField("user", "u1")
	mw.Close()
	code, b = post(mw.FormDataContentType(), mp.Bytes(), "")
	if code != 201 || b["file_name"] != "form.csv" || b["total"].(float64) != 2 {
		t.Fatalf("multipart: %d %v", code, b)
	}
	waitSvc(b["id"].(string), "u1")

	code, b = post("application/json", []byte(`{"file_name":"j.csv","csv":"product\nbread\n","user":"u2"}`), "")
	if code != 201 || b["file_name"] != "j.csv" {
		t.Fatalf("json: %d %v", code, b)
	}
	jid := b["id"].(string)
	waitSvc(jid, "u2")
	if code, _ := post("application/xml", []byte("<a/>"), ""); code != 415 {
		t.Fatalf("xml body: %d", code)
	}

	// The batch belongs to its end user: another one (or none) cannot read, stop or resume it.
	if resp, _ := e.do(t, "GET", svc+"/batches/"+jid+"?user=u1", key, nil); resp.StatusCode != 404 {
		t.Fatalf("another end user reads: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "GET", svc+"/batches/"+jid, key, nil); resp.StatusCode != 404 {
		t.Fatalf("anonymous reads: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", svc+"/batches/"+jid+"/stop?user=u1", key, nil); resp.StatusCode != 404 {
		t.Fatalf("another end user stops: %d", resp.StatusCode)
	}
	if _, l := e.do(t, "GET", svc+"/batches?user=u2", key, nil); len(l["data"].([]any)) != 1 || l["limits"].(map[string]any)["csv_kb"].(float64) != 512 {
		t.Fatalf("list: %v", l)
	}

	// Results as CSV.
	status, csv, hdr := e.getRaw(t, svc+"/batches/"+jid+"/results.csv?user=u2", key)
	if status != 200 || !strings.Contains(hdr.Get("Content-Disposition"), "j-results.csv") || !strings.Contains(csv, "bread,echo: Write a slogan for bread in a fun tone.,done,") {
		t.Fatalf("results: %d %s", status, csv)
	}

	// The same limits and file scan as the public page.
	for name, c := range map[string]struct{ file, csv, reason string }{
		"empty":     {"a.csv", "", "empty"},
		"missing":   {"a.csv", "tone\nfun\n", "missing_column"},
		"too many":  {"a.csv", "product\n" + strings.Repeat("p\n", 201), "too_many_rows"},
		"too large": {"a.csv", "product\n" + strings.Repeat("x", 513<<10), "file_rejected"},
		"not a csv": {"a.csv", "MZ\x90\x00\x03\x00\x00\x00\x04\x00\x00\x00\xff\xff", "file_rejected"},
		"program":   {"run.exe", "product\ntea\n", "file_rejected"},
	} {
		resp, b := e.do(t, "POST", svc+"/batches", key, map[string]any{"file_name": c.file, "csv": c.csv})
		em := errBody(b)
		got, _ := em["reason"].(string)
		if em["code"] == "file_rejected" {
			got = "file_rejected"
		}
		if resp.StatusCode != 422 || got != c.reason {
			t.Errorf("%s: %d %v", name, resp.StatusCode, b)
		}
	}
	// A raw upload too large for the limit is refused before it is read in full.
	if code, b := post("text/csv", []byte("product\n"+strings.Repeat("x", 2<<20)), ""); code != 422 || errBody(b)["reason"] != "too_large" {
		t.Fatalf("raw too large: %d %v", code, b)
	}

	// One batch at a time per key, whoever the end user is; another key has its own allowance.
	gate := make(chan struct{})
	llm.mu.Lock()
	llm.hold = gate
	llm.mu.Unlock()
	code, b = post("text/csv", []byte("product\na\nb\nc\nd\ne\nf\n"), "?user=u1")
	if code != 201 {
		t.Fatalf("slow start: %d %v", code, b)
	}
	slow := b["id"].(string)
	resp, b2 := e.do(t, "POST", svc+"/batches?user=u1", key, map[string]any{"csv": "product\na\n"})
	if resp.StatusCode != 409 || errCode(b2) != "batch_running" {
		t.Fatalf("second batch of the key: %d %v", resp.StatusCode, b2)
	}
	if resp, b2 = e.do(t, "POST", svc+"/batches?user=other", key, map[string]any{"csv": "product\na\n"}); resp.StatusCode != 409 || errCode(b2) != "batch_running" {
		t.Fatalf("another end user, same key: %d %v", resp.StatusCode, b2)
	}
	_, k2 := e.do(t, "POST", orbit+"/assistants/"+id+"/api-keys", tok, map[string]string{"name": "Second"})
	key2 := k2["secret"].(string)
	resp, b2 = e.do(t, "POST", svc+"/batches?user=u1", key2, map[string]any{"csv": "product\nz\n"})
	if resp.StatusCode != 201 {
		t.Fatalf("another key: %d %v", resp.StatusCode, b2)
	}
	if resp, _ := e.do(t, "POST", svc+"/batches/"+slow+"/stop?user=u1", key, nil); resp.StatusCode != 204 {
		t.Fatalf("stop: %d", resp.StatusCode)
	}
	close(gate)
	if st := waitSvc(slow, "u1"); st["status"] != "stopped" {
		t.Fatalf("stopped: %v", st)
	}
	_ = waitHTTPBatch(t, e, svc+"/batches/"+b2["id"].(string)+"?user=u1", key2)

	// "Run the rest": only what is not done runs.
	resp, b = e.do(t, "POST", svc+"/batches/"+slow+"/resume?user=u1", key, nil)
	if resp.StatusCode != 200 || b["status"] != "running" {
		t.Fatalf("resume: %d %v", resp.StatusCode, b)
	}
	if st := waitSvc(slow, "u1"); st["status"] != "done" || st["done"].(float64) != 6 {
		t.Fatalf("resumed: %v", st)
	}
	if resp, _ := e.do(t, "POST", svc+"/batches/"+slow+"/resume?user=u1", key, nil); resp.StatusCode != 409 {
		t.Fatalf("resume a finished batch: %d", resp.StatusCode)
	}

	// A batch interrupted by a restart is reported as such, and resumes.
	keyHash := sha256.Sum256([]byte(key))
	var keyID string
	e.db.R.QueryRow(`SELECT id FROM api_keys WHERE key_hash = ?`, keyHash[:]).Scan(&keyID)
	e.db.W.Exec(`INSERT INTO completion_batches(id, orbit_id, assistant_id, end_user, key_id, source, file_name, status, total, done, failed, columns_json, created_at)
		VALUES ('cut', ?, ?, 'api:u9', ?, 'api', 'cut.csv', 'running', 2, 1, 0, '["product"]', ?)`, strings.TrimPrefix(orbit, "/api/v1/orbits/"), id, keyID, time.Now().UnixMilli())
	e.db.W.Exec(`INSERT INTO completion_batch_rows(batch_id, idx, inputs_json, status, answer) VALUES ('cut', 0, '{"product":"a"}', 'done', 'old'), ('cut', 1, '{"product":"b"}', 'running', '')`)
	if _, b := e.do(t, "GET", svc+"/batches/cut?user=u9", key, nil); b["status"] != "interrupted" {
		t.Fatalf("interrupted: %v", b)
	}
	if resp, _ := e.do(t, "POST", svc+"/batches/cut/resume?user=u9", key, nil); resp.StatusCode != 200 {
		t.Fatalf("resume interrupted: %d", resp.StatusCode)
	}
	st := waitSvc("cut", "u9")
	if st["status"] != "done" || st["rows"].([]any)[0].(map[string]any)["answer"] != "old" || st["rows"].([]any)[1].(map[string]any)["answer"] != "echo: Write a slogan for b in a fun tone." {
		t.Fatalf("resumed interrupted: %v", st)
	}
}

func TestPublicBatchResume(t *testing.T) {
	e := newEnv(t)
	llm := newEchoLLM(t)
	_, _, _, code, _ := textGenApp(t, e, llm)
	base := "/api/v1/public/" + code + "/completion"
	gate := make(chan struct{})
	llm.mu.Lock()
	llm.hold = gate
	llm.mu.Unlock()
	resp, b := e.do(t, "POST", base+"/batches", "", map[string]any{"file_name": "x.csv", "csv": "product\na\nb\nc\nd\ne\n"})
	if resp.StatusCode != 201 {
		t.Fatalf("start: %d %v", resp.StatusCode, b)
	}
	id := b["id"].(string)
	e.do(t, "POST", base+"/batches/"+id+"/stop", "", nil)
	close(gate)
	if st := waitHTTPBatch(t, e, base+"/batches/"+id, ""); st["status"] != "stopped" {
		t.Fatalf("stopped: %v", st)
	}
	if resp, _ := newEnvClient(e).do(t, "POST", base+"/batches/"+id+"/resume", "", nil); resp.StatusCode != 404 {
		t.Fatalf("stranger resumes: %d", resp.StatusCode)
	}
	if resp, b = e.do(t, "POST", base+"/batches/"+id+"/resume", "", nil); resp.StatusCode != 200 {
		t.Fatalf("resume: %d %v", resp.StatusCode, b)
	}
	if st := waitHTTPBatch(t, e, base+"/batches/"+id, ""); st["status"] != "done" || st["done"].(float64) != 5 {
		t.Fatalf("resumed: %v", st)
	}
}
