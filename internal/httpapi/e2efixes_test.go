package httpapi

import (
	"io"
	"net/http"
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
