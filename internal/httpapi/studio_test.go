package httpapi

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func fakeOpenAI(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-test-000000" {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":{"message":"Incorrect API key provided"}}`)
			return
		}
		if r.URL.Path == "/models" {
			fmt.Fprint(w, `{"data":[{"id":"tiny"}]}`)
			return
		}
		for _, p := range []string{"Hel", "lo"} {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", p)
		}
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv
}

// sse reads a chat stream into (event, data) pairs.
func readSSE(t *testing.T, resp *http.Response) [][2]string {
	t.Helper()
	defer resp.Body.Close()
	var out [][2]string
	var ev string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			ev = line[7:]
		case strings.HasPrefix(line, "data: "):
			out = append(out, [2]string{ev, line[6:]})
		}
	}
	return out
}

func TestAssistantChatOverHTTP(t *testing.T) {
	e := newEnv(t)
	llm := fakeOpenAI(t)
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	tok := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", tok, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)

	resp, body := e.do(t, "POST", orbit+"/providers", tok, map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "wrong"})
	if resp.StatusCode != 422 || body["error"].(map[string]any)["code"] != "provider_key_invalid" {
		t.Fatalf("bad key: %d %v", resp.StatusCode, body)
	}
	resp, body = e.do(t, "POST", orbit+"/providers", tok, map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "sk-test-000000"})
	if resp.StatusCode != 201 {
		t.Fatalf("add provider: %d %v", resp.StatusCode, body)
	}
	cred := body["provider"].(map[string]any)
	if _, leaked := cred["api_key"]; leaked || cred["key_hint"] != "0000" {
		t.Fatalf("provider response %v", cred)
	}

	resp, body = e.do(t, "POST", orbit+"/assistants", tok, map[string]string{"name": "Support"})
	if resp.StatusCode != 201 {
		t.Fatalf("create assistant: %d %v", resp.StatusCode, body)
	}
	asst := orbit + "/assistants/" + body["id"].(string)
	resp, body = e.do(t, "POST", asst+"/chat", tok, map[string]string{"query": "hi"})
	if resp.StatusCode != 409 || body["error"].(map[string]any)["code"] != "assistant_not_configured" {
		t.Fatalf("unconfigured chat: %d %v", resp.StatusCode, body)
	}
	resp, body = e.do(t, "PUT", asst, tok, map[string]any{"name": "Support", "config": map[string]any{
		"prompt": "Be kind", "credential_id": cred["id"], "model": "tiny", "history_tokens": 2000,
		"params": map[string]any{"temperature": 3},
	}})
	if resp.StatusCode != 422 || body["error"].(map[string]any)["field"] != "temperature" {
		t.Fatalf("bad temperature: %d %v", resp.StatusCode, body)
	}
	resp, _ = e.do(t, "PUT", asst, tok, map[string]any{"name": "Support", "config": map[string]any{
		"prompt": "Be kind", "credential_id": cred["id"], "model": "tiny", "history_tokens": 2000,
	}})
	if resp.StatusCode != 200 {
		t.Fatalf("update: %d", resp.StatusCode)
	}
	// A config without history_tokens keeps the default memory, not zero.
	resp, body = e.do(t, "PUT", asst, tok, map[string]any{"name": "Support", "config": map[string]any{
		"prompt": "Be kind", "credential_id": cred["id"], "model": "tiny",
	}})
	if got := body["config"].(map[string]any)["history_tokens"]; resp.StatusCode != 200 || got != 4000.0 {
		t.Fatalf("default memory: %d %v", resp.StatusCode, got)
	}

	req, _ := http.NewRequest("POST", e.srv.URL+asst+"/chat", strings.NewReader(`{"query":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := e.client.Do(req)
	if err != nil || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("chat: %v %v", err, resp.Header)
	}
	events := readSSE(t, resp)
	var kinds, text []string
	var end map[string]any
	for _, ev := range events {
		kinds = append(kinds, ev[0])
		if ev[0] == "message" {
			var d map[string]string
			json.Unmarshal([]byte(ev[1]), &d)
			text = append(text, d["delta"])
		}
		if ev[0] == "message_end" {
			json.Unmarshal([]byte(ev[1]), &end)
		}
	}
	if strings.Join(kinds, ",") != "start,message,message,message_end" || strings.Join(text, "") != "Hello" {
		t.Fatalf("events %v", events)
	}
	if end["status"] != "done" || end["usage"].(map[string]any)["output_tokens"].(float64) != 2 {
		t.Fatalf("end %v", end)
	}

	_, convs := e.do(t, "GET", asst+"/conversations", tok, nil)
	conv := convs["data"].([]any)[0].(map[string]any)["id"].(string)
	_, msgs := e.do(t, "GET", asst+"/conversations/"+conv+"/messages", tok, nil)
	if m := msgs["data"].([]any)[0].(map[string]any); m["answer"] != "Hello" || m["query"] != "hi" {
		t.Fatalf("messages %v", msgs)
	}
}
