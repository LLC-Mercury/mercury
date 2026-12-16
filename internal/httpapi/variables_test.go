package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// recordingLLM is a fake provider that remembers the last system prompt.
type recordingLLM struct {
	*httptest.Server
	mu     sync.Mutex
	system string
}

func newRecordingLLM(t *testing.T) *recordingLLM {
	r := &recordingLLM{}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer sk-test-000000" {
			w.WriteHeader(401)
			return
		}
		if req.URL.Path == "/models" {
			fmt.Fprint(w, `{"data":[{"id":"tiny"}]}`)
			return
		}
		b, _ := io.ReadAll(req.Body)
		var body struct {
			Messages []struct{ Role, Content string } `json:"messages"`
		}
		_ = json.Unmarshal(b, &body)
		r.mu.Lock()
		for _, m := range body.Messages {
			if m.Role == "system" {
				r.system = m.Content
			}
		}
		r.mu.Unlock()
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hi\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *recordingLLM) lastSystem() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.system
}

// stream posts a chat turn and reads the whole answer.
func (e *env) stream(t *testing.T, path, token string, body any) int {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", e.srv.URL+path, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func errField(body map[string]any) (code, field string) {
	e, _ := body["error"].(map[string]any)
	code, _ = e["code"].(string)
	field, _ = e["field"].(string)
	return
}

func TestRequiredVariablesOnEveryEntryPoint(t *testing.T) {
	e := newEnv(t)
	llm := newRecordingLLM(t)
	tok, orbit := e.signUp(t, "ann@example.com")
	_, body := e.do(t, "POST", orbit+"/providers", tok, map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "sk-test-000000"})
	cred := body["provider"].(map[string]any)["id"]
	_, body = e.do(t, "POST", orbit+"/assistants", tok, map[string]string{"name": "Greeter"})
	asst := orbit + "/assistants/" + body["id"].(string)
	cfg := func(c map[string]any) {
		c["credential_id"], c["model"] = cred, "tiny"
		resp, b := e.do(t, "PUT", asst, tok, map[string]any{"name": "Greeter", "config": c})
		if resp.StatusCode != 200 {
			t.Fatalf("save: %d %v", resp.StatusCode, b)
		}
	}

	// Bad declarations are refused.
	for _, bad := range []map[string]any{
		{"name": "who", "type": "select"},
		{"name": "who", "type": "select", "options": []string{"a"}, "default": "b"},
		{"name": "who", "type": "number", "default": "x"},
		{"name": "who", "type": "color"},
	} {
		resp, b := e.do(t, "PUT", asst, tok, map[string]any{"name": "Greeter", "config": map[string]any{
			"prompt": "Hi {{who}}", "credential_id": cred, "model": "tiny", "variables": []any{bad}}})
		if resp.StatusCode != 422 {
			t.Fatalf("bad declaration %v: %d %v", bad, resp.StatusCode, b)
		}
	}

	cfg(map[string]any{"prompt": "Hi {{who}}, tone {{tone}}, age {{age}}, note {{note}}.", "greeting": "Hello",
		"variables": []any{
			map[string]any{"name": "who", "label": "Name", "required": true},
			map[string]any{"name": "tone", "type": "select", "options": []string{"formal", "casual"}, "default": "formal"},
			map[string]any{"name": "age", "type": "number"},
			map[string]any{"name": "ghost", "required": true}, // not in the prompt: dropped
		}})
	_, got := e.do(t, "GET", asst, tok, nil)
	specs := got["variable_specs"].([]any)
	if len(specs) != 4 || specs[0].(map[string]any)["required"] != true || specs[1].(map[string]any)["default"] != "formal" ||
		specs[3].(map[string]any)["name"] != "note" {
		t.Fatalf("variable_specs %v", specs)
	}
	if v := got["variables"].([]any); len(v) != 4 || v[0] != "who" {
		t.Fatalf("variables kept for old clients: %v", v)
	}

	// Console chat.
	chat := orbit + "/assistants/" + got["id"].(string) + "/chat"
	resp, b := e.do(t, "POST", chat, tok, map[string]any{"query": "hi"})
	if c, f := errField(b); resp.StatusCode != 422 || c != "missing_variable" || f != "who" {
		t.Fatalf("console without who: %d %v", resp.StatusCode, b)
	}
	resp, b = e.do(t, "POST", chat, tok, map[string]any{"query": "hi", "inputs": map[string]string{"who": "   "}})
	if c, f := errField(b); resp.StatusCode != 422 || c != "missing_variable" || f != "who" {
		t.Fatalf("console blank who: %d %v", resp.StatusCode, b)
	}
	resp, b = e.do(t, "POST", chat, tok, map[string]any{"query": "hi", "inputs": map[string]string{"who": "Ann", "tone": "rude"}})
	if c, f := errField(b); resp.StatusCode != 422 || c != "invalid_variable" || f != "tone" {
		t.Fatalf("console bad select: %d %v", resp.StatusCode, b)
	}
	resp, b = e.do(t, "POST", chat, tok, map[string]any{"query": "hi", "inputs": map[string]string{"who": "Ann", "age": "old"}})
	if c, f := errField(b); resp.StatusCode != 422 || c != "invalid_variable" || f != "age" {
		t.Fatalf("console bad number: %d %v", resp.StatusCode, b)
	}
	if st := e.stream(t, chat, tok, map[string]any{"query": "hi", "inputs": map[string]string{"who": "Ann"}}); st != 200 {
		t.Fatalf("console ok: %d", st)
	}
	if sys := llm.lastSystem(); sys != "Hi Ann, tone formal, age , note ." {
		t.Fatalf("the default was not applied: %q", sys)
	}
	// Compare is another console door to the same prompt.
	resp, b = e.do(t, "POST", orbit+"/assistants/"+got["id"].(string)+"/compare", tok, map[string]any{"query": "hi", "credential_id": cred, "model": "tiny"})
	if c, f := errField(b); resp.StatusCode != 422 || c != "missing_variable" || f != "who" {
		t.Fatalf("compare without who: %d %v", resp.StatusCode, b)
	}

	// Published: public page, Service API and MCP.
	e.do(t, "POST", asst+"/publish", tok, map[string]string{})
	_, b = e.do(t, "PUT", asst+"/public", tok, map[string]any{"enabled": true})
	code := b["public"].(map[string]any)["code"].(string)
	_, b = e.do(t, "POST", asst+"/api-keys", tok, map[string]string{"name": "k"})
	secret := b["secret"].(string)

	_, b = e.do(t, "GET", "/api/v1/public/"+code, "", nil)
	ps := b["variable_specs"].([]any)
	if len(ps) != 4 || ps[0].(map[string]any)["required"] != true {
		t.Fatalf("public page specs %v", b)
	}
	resp, b = e.do(t, "POST", "/api/v1/public/"+code+"/chat", "", map[string]any{"query": "hi"})
	if c, f := errField(b); resp.StatusCode != 422 || c != "missing_variable" || f != "who" {
		t.Fatalf("public without who: %d %v", resp.StatusCode, b)
	}
	resp, b = e.do(t, "POST", "/api/v1/public/"+code+"/chat", "", map[string]any{"query": "hi", "inputs": map[string]string{"who": "Bo", "tone": "x"}})
	if c, f := errField(b); resp.StatusCode != 422 || c != "invalid_variable" || f != "tone" {
		t.Fatalf("public bad select: %d %v", resp.StatusCode, b)
	}
	st := e.stream(t, "/api/v1/public/"+code+"/chat", "", map[string]any{"query": "hi", "inputs": map[string]string{"who": "Bo", "tone": "casual"}})
	if st != 200 || llm.lastSystem() != "Hi Bo, tone casual, age , note ." {
		t.Fatalf("public ok: %d %q", st, llm.lastSystem())
	}

	resp, b = e.do(t, "POST", "/api/v1/service/chat", secret, map[string]any{"query": "hi", "user": "u1", "stream": false})
	if c, f := errField(b); resp.StatusCode != 422 || c != "missing_variable" || f != "who" {
		t.Fatalf("service without who: %d %v", resp.StatusCode, b)
	}
	resp, b = e.do(t, "POST", "/api/v1/service/chat", secret, map[string]any{"query": "hi", "user": "u1", "stream": false, "inputs": map[string]string{"who": "Cy"}})
	if resp.StatusCode != 200 {
		t.Fatalf("service ok: %d %v", resp.StatusCode, b)
	}
	// Later turns of the same conversation do not ask again.
	resp, b = e.do(t, "POST", "/api/v1/service/chat", secret, map[string]any{"query": "more", "user": "u1", "stream": false, "conversation_id": b["conversation_id"]})
	if resp.StatusCode != 200 {
		t.Fatalf("service follow-up: %d %v", resp.StatusCode, b)
	}

	mcp := func(method string, params any) map[string]any {
		resp, out := e.do(t, "POST", "/mcp", secret, map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		if resp.StatusCode != 200 {
			t.Fatalf("mcp %s: %d %v", method, resp.StatusCode, out)
		}
		return out["result"].(map[string]any)
	}
	tools := mcp("tools/list", map[string]any{})["tools"].([]any)
	schema := tools[0].(map[string]any)["inputSchema"].(map[string]any)
	inputs := schema["properties"].(map[string]any)["inputs"].(map[string]any)
	if req := inputs["required"].([]any); len(req) != 1 || req[0] != "who" {
		t.Fatalf("mcp schema %v", inputs)
	}
	if enum := inputs["properties"].(map[string]any)["tone"].(map[string]any)["enum"].([]any); len(enum) != 2 {
		t.Fatalf("mcp enum %v", inputs)
	}
	if r := schema["required"].([]any); len(r) != 1 {
		t.Fatalf("mcp top-level required %v", r)
	}
	res := mcp("tools/call", map[string]any{"name": "ask", "arguments": map[string]any{"query": "hi"}})
	sc, _ := res["structuredContent"].(map[string]any)
	if res["isError"] != true || sc["code"] != "missing_variable" || sc["field"] != "who" {
		t.Fatalf("mcp without who: %v", res)
	}
	res = mcp("tools/call", map[string]any{"name": "ask", "arguments": map[string]any{"query": "hi", "inputs": map[string]any{"who": "Di", "age": 7}}})
	if res["isError"] == true || llm.lastSystem() != "Hi Di, tone formal, age 7, note ." {
		t.Fatalf("mcp ok: %v %q", res, llm.lastSystem())
	}
}

// An assistant that never declared its variables behaves as before: every
// placeholder is optional text, and a missing one is an empty string.
func TestUndeclaredVariablesStayOptional(t *testing.T) {
	e := newEnv(t)
	llm := newRecordingLLM(t)
	tok, orbit := e.signUp(t, "ann@example.com")
	_, body := e.do(t, "POST", orbit+"/providers", tok, map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "sk-test-000000"})
	cred := body["provider"].(map[string]any)["id"]
	_, body = e.do(t, "POST", orbit+"/assistants", tok, map[string]string{"name": "Old"})
	id := body["id"].(string)
	e.do(t, "PUT", orbit+"/assistants/"+id, tok, map[string]any{"name": "Old", "config": map[string]any{
		"prompt": "Hello {{who}}!", "credential_id": cred, "model": "tiny"}})
	_, got := e.do(t, "GET", orbit+"/assistants/"+id, tok, nil)
	if s := got["variable_specs"].([]any)[0].(map[string]any); s["name"] != "who" || s["required"] == true {
		t.Fatalf("specs %v", got["variable_specs"])
	}
	if st := e.stream(t, orbit+"/assistants/"+id+"/chat", tok, map[string]any{"query": "hi"}); st != 200 {
		t.Fatalf("chat: %d", st)
	}
	if llm.lastSystem() != "Hello !" {
		t.Fatalf("system %q", llm.lastSystem())
	}
}
