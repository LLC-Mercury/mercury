package httpapi

import (
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
)

func TestPublishPublicLinkAndServiceAPI(t *testing.T) {
	e := newEnv(t)
	llm := fakeOpenAI(t)
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	tok := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", tok, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	_, body := e.do(t, "POST", orbit+"/providers", tok, map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "sk-test-000000"})
	cred := body["provider"].(map[string]any)["id"]
	_, body = e.do(t, "POST", orbit+"/assistants", tok, map[string]string{"name": "Support"})
	asst := orbit + "/assistants/" + body["id"].(string)
	e.do(t, "PUT", asst, tok, map[string]any{"name": "Support", "config": map[string]any{
		"prompt": "Be kind", "greeting": "Hi there", "credential_id": cred, "model": "tiny"}})

	resp, body := e.do(t, "PUT", asst+"/public", tok, map[string]any{"enabled": true})
	if resp.StatusCode != 409 || body["error"].(map[string]any)["code"] != "assistant_not_published" {
		t.Fatalf("link before publishing: %d %v", resp.StatusCode, body)
	}
	resp, body = e.do(t, "POST", asst+"/publish", tok, map[string]string{"notes": "launch"})
	if resp.StatusCode != 200 || body["live"].(map[string]any)["number"].(float64) != 1 {
		t.Fatalf("publish: %d %v", resp.StatusCode, body)
	}
	_, body = e.do(t, "PUT", asst+"/public", tok, map[string]any{"enabled": true})
	code := body["public"].(map[string]any)["code"].(string)

	// A fresh browser on the public page.
	jar, _ := cookiejar.New(nil)
	visitor := &env{srv: e.srv, client: &http.Client{Jar: jar}}
	resp, body = visitor.do(t, "GET", "/api/v1/public/"+code, "", nil)
	if resp.StatusCode != 200 || body["name"] != "Support" || body["greeting"] != "Hi there" {
		t.Fatalf("public info: %d %v", resp.StatusCode, body)
	}
	if _, leaked := body["prompt"]; leaked {
		t.Fatal("the instruction must stay private")
	}
	req, _ := http.NewRequest("POST", e.srv.URL+"/api/v1/public/"+code+"/chat", strings.NewReader(`{"query":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := visitor.client.Do(req)
	if err != nil || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("public chat: %v %v", err, resp.Status)
	}
	if ev := readSSE(t, resp); len(ev) != 4 || ev[3][0] != "message_end" {
		t.Fatalf("public chat events %v", ev)
	}
	_, body = visitor.do(t, "GET", "/api/v1/public/"+code+"/conversations", "", nil)
	if len(body["data"].([]any)) != 1 {
		t.Fatalf("visitor conversations %v", body)
	}
	_, body = e.do(t, "GET", "/api/v1/public/"+code+"/conversations", "", nil)
	if len(body["data"].([]any)) != 0 {
		t.Fatal("another browser must not see the visitor's conversations")
	}
	resp, _ = visitor.do(t, "POST", "/api/v1/public/"+code+"/chat", "", map[string]string{"query": "hi"}, "Origin", "https://evil.example")
	if resp.StatusCode != 200 || resp.Header.Get("Access-Control-Allow-Origin") != "https://evil.example" {
		// Public chat answers other sites (the widget); TestWidgetCORS covers limiting them.
		t.Fatalf("cross-site post to the public chat: %d", resp.StatusCode)
	}
	resp, _ = visitor.do(t, "POST", asst+"/publish", tok, map[string]string{}, "Origin", "https://evil.example")
	if resp.StatusCode != 403 {
		t.Fatalf("cross-site post to the console: %d", resp.StatusCode)
	}
	resp, _ = visitor.do(t, "GET", "/api/v1/public/nope", "", nil)
	if resp.StatusCode != 404 {
		t.Fatalf("unknown link: %d", resp.StatusCode)
	}

	// Service API.
	resp, body = e.do(t, "POST", asst+"/api-keys", tok, map[string]string{"name": "Backend"})
	if resp.StatusCode != 201 {
		t.Fatalf("create key: %d %v", resp.StatusCode, body)
	}
	secret := body["secret"].(string)
	resp, _ = e.do(t, "GET", "/api/v1/service/app", "mk-nope", nil)
	if resp.StatusCode != 401 {
		t.Fatalf("bad key: %d", resp.StatusCode)
	}
	resp, body = e.do(t, "POST", "/api/v1/service/chat", secret, map[string]any{"query": "hi", "stream": false})
	if resp.StatusCode != 422 || body["error"].(map[string]any)["field"] != "user" {
		t.Fatalf("no user: %d %v", resp.StatusCode, body)
	}
	for _, blank := range []string{"  ", "\t\n"} {
		resp, body = e.do(t, "POST", "/api/v1/service/chat", secret, map[string]any{"query": "hi", "user": blank, "stream": false})
		if resp.StatusCode != 422 || body["error"].(map[string]any)["field"] != "user" {
			t.Fatalf("blank user %q: %d %v", blank, resp.StatusCode, body)
		}
	}
	resp, body = e.do(t, "POST", "/api/v1/service/chat", secret, map[string]any{"query": "hi", "user": "client-42", "stream": false})
	if resp.StatusCode != 200 || body["answer"] != "Hello" || body["status"] != "done" {
		t.Fatalf("blocking chat: %d %v", resp.StatusCode, body)
	}
	resp, body = e.do(t, "GET", "/api/v1/service/conversations?user=client-42", secret, nil)
	if resp.StatusCode != 200 || len(body["data"].([]any)) != 1 {
		t.Fatalf("api conversations: %d %v", resp.StatusCode, body)
	}
	_, body = e.do(t, "GET", asst+"/api-keys", tok, nil)
	k := body["data"].([]any)[0].(map[string]any)
	if _, leaked := k["secret"]; leaked || !strings.HasPrefix(secret, k["prefix"].(string)) {
		t.Fatalf("key list %v", k)
	}
	e.do(t, "DELETE", asst+"/api-keys/"+k["id"].(string), tok, nil)
	if resp, _ = e.do(t, "GET", "/api/v1/service/app", secret, nil); resp.StatusCode != 401 {
		t.Fatalf("revoked key: %d", resp.StatusCode)
	}
}
