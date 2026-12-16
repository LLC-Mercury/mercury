package httpapi

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func getText(t *testing.T, e *env, path, tok string, headers ...string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", e.srv.URL+path, nil)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestBlueprintKeepsPageSettingsWithVoice(t *testing.T) {
	e := newEnv(t)
	tok, orbit, id, _ := publishedAssistant(t, e)
	_, a := e.do(t, "GET", orbit+"/assistants/"+id, tok, nil)
	cred := a["config"].(map[string]any)["credential_id"].(string)
	resp, body := e.do(t, "PUT", orbit+"/apps/"+id+"/site", tok, map[string]any{"title": "Helpdesk", "starters": []string{"Hello?"}, "follow_ups": true,
		"voice": map[string]any{"stt": map[string]any{"credential_id": cred, "model": "whisper-1"}}})
	if resp.StatusCode != 200 {
		t.Fatalf("save site: %d %v", resp.StatusCode, body)
	}
	_, text := getText(t, e, orbit+"/apps/"+id+"/blueprint", tok)
	if strings.Contains(text, cred) || !strings.Contains(text, "whisper-1") {
		t.Fatalf("export leaks or loses the voice provider:\n%s", text)
	}
	// Same orbit: the voice comes back with the rest.
	resp, body = e.do(t, "POST", orbit+"/blueprints", tok, map[string]string{"blueprint": text})
	if resp.StatusCode != 201 || len(body["warnings"].([]any)) != 0 {
		t.Fatalf("import: %d %v", resp.StatusCode, body)
	}
	_, site := e.do(t, "GET", orbit+"/apps/"+body["id"].(string)+"/site", tok, nil)
	stt := site["voice"].(map[string]any)["stt"].(map[string]any)
	if site["title"] != "Helpdesk" || stt["credential_id"] != cred {
		t.Fatalf("site %v", site)
	}
	// The provider is missing here: only the voice goes, with a warning.
	missing := strings.Replace(strings.Replace(text, "kind: openai_compatible", "kind: anthropic", -1), "name: Main", "name: Gone", -1)
	resp, body = e.do(t, "POST", orbit+"/blueprints", tok, map[string]string{"blueprint": missing})
	if resp.StatusCode != 201 {
		t.Fatalf("import: %d %v", resp.StatusCode, body)
	}
	var sawSite bool
	for _, w := range body["warnings"].([]any) {
		if w.(map[string]any)["what"] == "site" {
			sawSite = true
		}
	}
	_, site = e.do(t, "GET", orbit+"/apps/"+body["id"].(string)+"/site", tok, nil)
	if !sawSite || site["title"] != "Helpdesk" || site["follow_ups"] != true || site["voice"].(map[string]any)["stt"] != nil {
		t.Fatalf("missing provider: warnings %v site %v", body["warnings"], site)
	}
	// Settings that cannot be saved are reported, not dropped silently.
	bad := strings.Replace(text, "accent: mercury", "accent: neon", 1)
	resp, body = e.do(t, "POST", orbit+"/blueprints", tok, map[string]string{"blueprint": bad})
	ws, _ := body["warnings"].([]any)
	if resp.StatusCode != 201 || len(ws) != 1 || ws[0].(map[string]any)["what"] != "site" || ws[0].(map[string]any)["message"] == "" {
		t.Fatalf("bad settings: %d %v", resp.StatusCode, body)
	}
}

func TestInsightsExportNeedsEditor(t *testing.T) {
	e := newEnv(t)
	tok, orbit, _, _ := publishedAssistant(t, e)
	viewer := e.member(t, tok, orbit, "vi@example.com", "viewer")
	resp, body := getText(t, e, orbit+"/insights/export", viewer)
	if resp.StatusCode != 403 || resp.Header.Get("Content-Disposition") != "" || strings.Contains(body, "time,app") {
		t.Fatalf("viewer export: %d %v %q", resp.StatusCode, resp.Header, body)
	}
	if resp, _ = getText(t, e, orbit+"/insights/export", tok); resp.StatusCode != 200 {
		t.Fatalf("owner export: %d", resp.StatusCode)
	}
}

func TestMCPRefusesBadKeyUpFront(t *testing.T) {
	e := newEnv(t)
	tok, orbit, id, _ := publishedAssistant(t, e)
	_, body := e.do(t, "POST", orbit+"/assistants/"+id+"/api-keys", tok, map[string]string{"name": "MCP"})
	key, keyID := body["secret"].(string), body["key"].(map[string]any)["id"].(string)
	call := func(key string) *http.Response {
		resp, _ := rawPost(t, e, "/mcp", "application/json", []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`), "Authorization", "Bearer "+key)
		return resp
	}
	if resp := call(key); resp.StatusCode != 200 {
		t.Fatalf("good key: %d", resp.StatusCode)
	}
	for name, k := range map[string]string{"unknown": "mk-nonsense", "revoked": key} {
		if name == "revoked" {
			e.do(t, "DELETE", orbit+"/assistants/"+id+"/api-keys/"+keyID, tok, nil)
		}
		if resp := call(k); resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") == "" {
			t.Fatalf("%s key: %d %v", name, resp.StatusCode, resp.Header)
		}
	}
}

func TestAcceptsEncoding(t *testing.T) {
	for _, c := range []struct {
		header, coding string
		want           bool
	}{
		{"gzip", "gzip", true}, {"gzip, br", "br", true}, {"gzip;q=0", "gzip", false}, {"br;q=0, gzip", "br", false},
		{"br;q=0, gzip", "gzip", true}, {"gzip;q=0.5", "gzip", true}, {"*", "gzip", true}, {"*;q=0", "gzip", false},
		{"*;q=0, gzip", "gzip", true}, {"identity", "gzip", false}, {"", "gzip", false}, {"GZIP", "gzip", true}, {"gzip;q=abc", "gzip", false},
	} {
		if got := acceptsEncoding(c.header, c.coding); got != c.want {
			t.Errorf("acceptsEncoding(%q, %q) = %v", c.header, c.coding, got)
		}
	}
}

func TestEmbedScriptEncodingAndHead(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.EmbedJS = map[string][]byte{"": []byte("/*widget*/"), "gzip": []byte("GZ")} })
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	do := func(method, enc string) (*http.Response, string) {
		req, _ := http.NewRequest(method, e.srv.URL+"/embed.js", nil)
		req.Header.Set("Accept-Encoding", enc)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	if resp, b := do("GET", "gzip;q=0"); resp.Header.Get("Content-Encoding") != "" || b != "/*widget*/" {
		t.Fatalf("gzip;q=0: %v %q", resp.Header, b)
	}
	if resp, b := do("GET", "gzip"); resp.Header.Get("Content-Encoding") != "gzip" || b != "GZ" {
		t.Fatalf("gzip: %v %q", resp.Header, b)
	}
	resp, b := do("HEAD", "gzip")
	if resp.StatusCode != 200 || b != "" || resp.Header.Get("Content-Length") != "2" || resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("HEAD: %d %v %q", resp.StatusCode, resp.Header, b)
	}
	resp, _ = do("HEAD", "identity")
	if resp.Header.Get("Content-Length") != "10" {
		t.Fatalf("HEAD plain: %v", resp.Header)
	}
}

func TestPublicSpeechHidesProviderError(t *testing.T) {
	e := newEnv(t)
	tok, orbit, id, code := publishedAssistant(t, e)
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			io.WriteString(w, `{"data":[{"id":"tiny"}]}`)
			return
		}
		w.WriteHeader(500)
		io.WriteString(w, `{"error":{"message":"SECRET upstream detail org-4711"}}`)
	}))
	t.Cleanup(broken.Close)
	_, body := e.do(t, "POST", orbit+"/providers", tok, map[string]string{"kind": "openai_compatible", "base_url": broken.URL, "api_key": "sk-audio-000000", "name": "Speech"})
	cred := body["provider"].(map[string]any)["id"].(string)
	resp, body := e.do(t, "PUT", orbit+"/apps/"+id+"/site", tok, map[string]any{"voice": map[string]any{
		"tts": map[string]any{"credential_id": cred, "model": "tts-1"}, "stt": map[string]any{"credential_id": cred, "model": "whisper-1"}}})
	if resp.StatusCode != 200 {
		t.Fatalf("site: %d %v", resp.StatusCode, body)
	}
	pub := "/api/v1/public/" + code
	r, out := rawPost(t, e, pub+"/tts", "application/json", []byte(`{"text":"hi"}`))
	if r.StatusCode != 502 || strings.Contains(string(out), "SECRET") || !strings.Contains(string(out), "provider_error") {
		t.Fatalf("tts: %d %s", r.StatusCode, out)
	}
	r, out = rawPost(t, e, pub+"/stt", "audio/webm", []byte{1, 2, 3})
	if r.StatusCode != 502 || strings.Contains(string(out), "SECRET") {
		t.Fatalf("stt: %d %s", r.StatusCode, out)
	}
}

func TestPublicChatHidesCostUsageAndModel(t *testing.T) {
	e := newEnv(t)
	tok, orbit, id, code := publishedAssistant(t, e)
	hidden := func(s string) bool {
		return !strings.Contains(s, `"cost"`) && !strings.Contains(s, `"usage"`) && !strings.Contains(s, `"model"`) && !strings.Contains(s, "tiny")
	}
	pub := "/api/v1/public/" + code
	r, out := rawPost(t, e, pub+"/chat", "application/json", []byte(`{"query":"hi","stream":false}`))
	if r.StatusCode != 200 || !strings.Contains(string(out), "Hello") || !hidden(string(out)) {
		t.Fatalf("public blocking chat: %d %s", r.StatusCode, out)
	}
	r, out = rawPost(t, e, pub+"/chat", "application/json", []byte(`{"query":"hi"}`))
	var end string
	for _, ev := range readSSEBytes(t, out) {
		if ev[0] == "message_end" {
			end = ev[1]
		}
	}
	if r.StatusCode != 200 || end == "" || !hidden(end) {
		t.Fatalf("public stream message_end: %d %q", r.StatusCode, end)
	}
	// The service API keeps them.
	_, body := e.do(t, "POST", orbit+"/assistants/"+id+"/api-keys", tok, map[string]string{"name": "svc"})
	r, out = rawPost(t, e, "/api/v1/service/chat", "application/json", []byte(`{"query":"hi","user":"u1","stream":false}`), "Authorization", "Bearer "+body["secret"].(string))
	if r.StatusCode != 200 || !strings.Contains(string(out), `"usage"`) || !strings.Contains(string(out), `"cost"`) {
		t.Fatalf("service chat: %d %s", r.StatusCode, out)
	}
}

func readSSEBytes(t *testing.T, b []byte) [][2]string {
	t.Helper()
	return readSSE(t, &http.Response{Body: io.NopCloser(bytes.NewReader(b))})
}

func TestKeyListsAreForEditors(t *testing.T) {
	e := newTemplatesEnv(t)
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	owner := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", owner, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	viewer := e.member(t, owner, orbit, "vi@example.com", "viewer")
	editor := e.member(t, owner, orbit, "ed@example.com", "editor")
	_, asst := e.do(t, "POST", orbit+"/assistants", owner, map[string]string{"name": "Support"})
	_, f := e.do(t, "POST", orbit+"/flows", owner, map[string]string{"name": "Greeter", "kind": "flow"})
	for _, path := range []string{orbit + "/assistants/" + asst["id"].(string) + "/api-keys", orbit + "/flows/" + f["id"].(string) + "/api-keys"} {
		e.do(t, "POST", path, owner, map[string]string{"name": "k"})
		if resp, _ := e.do(t, "GET", path, viewer, nil); resp.StatusCode != 403 {
			t.Fatalf("viewer %s: %d", path, resp.StatusCode)
		}
		resp, body := e.do(t, "GET", path, editor, nil)
		if resp.StatusCode != 200 || len(body["data"].([]any)) != 1 {
			t.Fatalf("editor %s: %d %v", path, resp.StatusCode, body)
		}
	}
}
