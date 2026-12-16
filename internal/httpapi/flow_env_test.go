package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"mercury/internal/connector"
	"mercury/internal/egress"
	"mercury/internal/flow"
	"mercury/internal/jobs"
	"mercury/internal/library"
	"mercury/internal/moderation"
)

// newEnvModEnv is the RBAC env with flows that can keep secrets and with
// content moderation switched on.
func newEnvModEnv(t *testing.T) *rbacEnv {
	t.Helper()
	dir := t.TempDir()
	e := newEnv(t, func(d *Deps) {
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		q := jobs.NewQueue(d.DB, log)
		d.Library = library.New(d.DB, d.Identity, d.Studio, q, library.Options{FilesDir: filepath.Join(dir, "files"), Log: log})
		kr := testKeyring
		d.Moderation = moderation.New(d.DB, kr, d.Identity, moderation.Options{Client: egress.NewClient(egress.Options{AllowPrivate: true}), Models: d.Studio, Log: log})
		d.Studio.SetModerator(d.Moderation)
		d.Flows = flow.New(d.DB, d.Identity, nil, flow.Options{Log: log, Keys: kr, Moderator: d.Moderation})
		d.Connectors = connector.New(d.DB, kr, d.Identity, egress.NewClient(egress.Options{}), connector.Options{Log: log})
		t.Cleanup(d.Connectors.Close)
		d.Studio.SetToolbox(knownToolbox{})
	})
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	owner := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", owner, nil)
	return &rbacEnv{env: e, owner: owner, orbit: "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)}
}

const apiSecret = "sk-live-VERY-secret-value-9876"

func (e *rbacEnv) newFlow(t *testing.T, kind string) string {
	t.Helper()
	resp, b := e.do(t, "POST", e.orbit+"/flows", e.owner, map[string]string{"name": "F", "kind": kind})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create flow: %d %v", resp.StatusCode, b)
	}
	return b["id"].(string)
}

func rawJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestFlowEnvironmentOverHTTP(t *testing.T) {
	e := newEnvModEnv(t)
	id := e.newFlow(t, "flow")
	path := e.orbit + "/flows/" + id + "/env"

	// Empty at first, with the system variables documented.
	resp, b := e.do(t, "GET", path, e.owner, nil)
	if resp.StatusCode != 200 || len(b["env"].([]any)) != 0 {
		t.Fatalf("get: %d %v", resp.StatusCode, b)
	}
	sys := map[string]bool{}
	for _, v := range b["system"].([]any) {
		sys[v.(map[string]any)["name"].(string)] = true
	}
	for _, n := range []string{"run_id", "flow_id", "app_version", "user_id", "source", "timestamp", "query", "conversation_id", "dialogue_count"} {
		if !sys[n] {
			t.Errorf("system variable %s is not documented", n)
		}
	}

	resp, b = e.do(t, "PUT", path, e.owner, map[string]any{"env": []map[string]any{
		{"name": "BASE_URL", "type": "string", "value": "https://api.example.com"},
		{"name": "RETRIES", "type": "number", "value": "3"},
		{"name": "API_TOKEN", "type": "secret", "value": apiSecret},
	}})
	if resp.StatusCode != 200 {
		t.Fatalf("put: %d %v", resp.StatusCode, b)
	}
	if strings.Contains(rawJSON(b), apiSecret) {
		t.Fatalf("the response carries the secret: %v", b)
	}
	var token map[string]any
	for _, v := range b["env"].([]any) {
		if m := v.(map[string]any); m["name"] == "API_TOKEN" {
			token = m
		}
	}
	if token == nil || token["has_value"] != true || token["value"] != "" || token["enc"] != nil {
		t.Fatalf("masked secret: %v", token)
	}

	// Every other way to read the flow is masked as well.
	for _, p := range []string{"/flows/" + id, "/flows/" + id + "/env"} {
		_, got := e.do(t, "GET", e.orbit+p, e.owner, nil)
		if raw := rawJSON(got); strings.Contains(raw, apiSecret) || strings.Contains(raw, `"enc"`) {
			t.Fatalf("GET %s leaks: %s", p, raw)
		}
	}
	// A graph PATCH leaves the environment alone, whatever the body says.
	_, cur := e.do(t, "GET", e.orbit+"/flows/"+id, e.owner, nil)
	g := cur["graph"].(map[string]any)
	g["env"] = []any{}
	resp, b = e.do(t, "PATCH", e.orbit+"/flows/"+id, e.owner, map[string]any{"graph": g, "revision": cur["revision"]})
	if resp.StatusCode != 200 || len(b["graph"].(map[string]any)["env"].([]any)) != 3 {
		t.Fatalf("patch: %d %v", resp.StatusCode, b)
	}
	// Publishing keeps masked reads too.
	resp, b = e.do(t, "POST", e.orbit+"/flows/"+id+"/publish", e.owner, map[string]string{"notes": "v1"})
	if resp.StatusCode != 200 || strings.Contains(rawJSON(b), apiSecret) {
		t.Fatalf("publish: %d %v", resp.StatusCode, b)
	}
	liveID := b["live"].(map[string]any)["id"].(string)
	_, ver := e.do(t, "GET", e.orbit+"/flows/"+id+"/versions/"+liveID, e.owner, nil)
	if raw := rawJSON(ver); strings.Contains(raw, apiSecret) || strings.Contains(raw, `"enc"`) || !strings.Contains(raw, "API_TOKEN") {
		t.Fatalf("version read: %s", raw)
	}

	// Validation errors name the field.
	resp, b = e.do(t, "PUT", path, e.owner, map[string]any{"env": []map[string]any{{"name": "9bad", "type": "string"}}})
	if resp.StatusCode != http.StatusUnprocessableEntity || b["error"].(map[string]any)["field"] != "env.0.name" {
		t.Fatalf("bad name: %d %v", resp.StatusCode, b)
	}

	// Export: the secret keeps its name and loses its value, in the file and in templates.
	resp2, err := e.client.Do(func() *http.Request {
		r, _ := http.NewRequest("GET", e.srv.URL+e.orbit+"/apps/"+id+"/blueprint", nil)
		r.Header.Set("Authorization", "Bearer "+e.owner)
		return r
	}())
	if err != nil {
		t.Fatal(err)
	}
	file, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != 200 || strings.Contains(string(file), apiSecret) || !strings.Contains(string(file), "API_TOKEN") ||
		!strings.Contains(string(file), "https://api.example.com") {
		t.Fatalf("blueprint: %d\n%s", resp2.StatusCode, file)
	}
	// Importing it brings the variables back with the secret empty.
	resp, b = e.do(t, "POST", e.orbit+"/blueprints", e.owner, map[string]string{"blueprint": string(file), "name": "Copy"})
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != 200 {
		t.Fatalf("import: %d %v", resp.StatusCode, b)
	}
	newID, _ := b["id"].(string)
	if newID == "" {
		newID, _ = b["app_id"].(string)
	}
	_, imported := e.do(t, "GET", e.orbit+"/flows/"+newID+"/env", e.owner, nil)
	vars := imported["env"].([]any)
	if len(vars) != 3 {
		t.Fatalf("imported env: %v", imported)
	}
	for _, v := range vars {
		if m := v.(map[string]any); m["name"] == "API_TOKEN" && m["has_value"] == true {
			t.Fatalf("the imported secret has a value: %v", m)
		}
	}

	// Who may change it: editors; viewers read.
	viewer := e.member(t, e.owner, e.orbit, "vi@example.com", "viewer")
	if resp, _ := e.do(t, "GET", path, viewer, nil); resp.StatusCode != 200 {
		t.Fatalf("viewer read: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "PUT", path, viewer, map[string]any{"env": []any{}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer write: %d", resp.StatusCode)
	}

	// The audit log says what changed, never a value.
	_, aud := e.do(t, "GET", e.orbit+"/audit?action=flow.env.update", e.owner, nil)
	raw := rawJSON(aud)
	if !strings.Contains(raw, "flow.env.update") || strings.Contains(raw, apiSecret) || !strings.Contains(raw, "API_TOKEN") {
		t.Fatalf("audit: %s", raw)
	}
}

func TestCustomRolesAndEnvRoutes(t *testing.T) {
	e := newEnvModEnv(t)
	id := e.newFlow(t, "flow")
	_, b := e.do(t, "POST", e.orbit+"/assistants", e.owner, map[string]string{"name": "A"})
	asst := b["id"].(string)
	analyst := e.makeRole(t, map[string]any{"name": "Analyst", "base_role": "viewer", "access": map[string]string{"launch": "view"}})
	flows := e.makeRole(t, map[string]any{"name": "Flows", "base_role": "editor", "access": map[string]string{"flows": "edit"}})
	an := e.member(t, e.owner, e.orbit, "an@example.com", "viewer")
	fl := e.member(t, e.owner, e.orbit, "fl@example.com", "editor")
	e.assign(t, e.accountID(t, an), analyst)
	e.assign(t, e.accountID(t, fl), flows)
	e.run(t, "analyst", an, []call{
		{"GET", "/flows/" + id + "/env", nil, true},
		{"PUT", "/flows/" + id + "/env", map[string]any{"env": []any{}}, true},
		{"GET", "/apps/" + asst + "/moderation", nil, true},
		{"PUT", "/apps/" + asst + "/moderation", map[string]any{}, true},
		{"POST", "/apps/" + asst + "/moderation/test", map[string]any{}, true},
	})
	e.run(t, "flows", fl, []call{
		{"GET", "/flows/" + id + "/env", nil, false},
		{"PUT", "/flows/" + id + "/env", map[string]any{"env": []any{}}, false},
		{"GET", "/apps/" + id + "/moderation", nil, false},
		{"PUT", "/apps/" + id + "/moderation", map[string]any{"provider": "keywords"}, false},
	})
}

func TestModerationOverHTTP(t *testing.T) {
	e := newEnvModEnv(t)
	_, b := e.do(t, "POST", e.orbit+"/assistants", e.owner, map[string]string{"name": "Support"})
	asst := b["id"].(string)
	path := e.orbit + "/apps/" + asst + "/moderation"

	resp, b := e.do(t, "GET", path, e.owner, nil)
	if resp.StatusCode != 200 || b["input"] != false || b["output"] != false || b["provider"] != "keywords" {
		t.Fatalf("defaults: %d %v", resp.StatusCode, b)
	}
	resp, b = e.do(t, "PUT", path, e.owner, map[string]any{"input": true, "output": true, "provider": "keywords",
		"keywords": []string{"alpha", "Beta gamma"}, "preset": "Sorry, no."})
	if resp.StatusCode != 200 || b["preset"] != "Sorry, no." || len(b["keywords"].([]any)) != 2 {
		t.Fatalf("put: %d %v", resp.StatusCode, b)
	}
	resp, b = e.do(t, "POST", path+"/test", e.owner, map[string]string{"point": "input", "text": "say BETA   gamma"})
	if resp.StatusCode != 200 || b["flagged"] != true || b["reply"] != "Sorry, no." || b["reason"] != "keyword: Beta gamma" {
		t.Fatalf("test: %d %v", resp.StatusCode, b)
	}
	// The api provider: the key goes in, never comes out; the audit has no key and no words.
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"flagged":false}`) }))
	defer api.Close()
	resp, b = e.do(t, "PUT", path, e.owner, map[string]any{"input": true, "provider": "api", "url": api.URL, "api_key": "hook-secret-key-555", "fail_closed": true})
	if resp.StatusCode != 200 || b["has_key"] != true || strings.Contains(rawJSON(b), "hook-secret-key-555") || b["fail_closed"] != true {
		t.Fatalf("api: %d %v", resp.StatusCode, b)
	}
	_, got := e.do(t, "GET", path, e.owner, nil)
	if strings.Contains(rawJSON(got), "hook-secret-key-555") || got["has_key"] != true {
		t.Fatalf("get: %v", got)
	}
	_, aud := e.do(t, "GET", e.orbit+"/audit?action=moderation.update", e.owner, nil)
	if raw := rawJSON(aud); !strings.Contains(raw, "moderation.update") || strings.Contains(raw, "hook-secret-key-555") || strings.Contains(raw, "Beta gamma") {
		t.Fatalf("audit: %s", raw)
	}
	// Validation.
	resp, b = e.do(t, "PUT", path, e.owner, map[string]any{"provider": "api", "url": "file:///etc/passwd"})
	if resp.StatusCode != http.StatusUnprocessableEntity || b["error"].(map[string]any)["field"] != "url" {
		t.Fatalf("bad url: %d %v", resp.StatusCode, b)
	}
	many := make([]string, 101)
	for i := range many {
		many[i] = "w" + strings.Repeat("x", i%7) + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	resp, b = e.do(t, "PUT", path, e.owner, map[string]any{"input": true, "provider": "keywords", "keywords": many})
	if resp.StatusCode != http.StatusUnprocessableEntity || b["error"].(map[string]any)["field"] != "keywords" {
		t.Fatalf("101 words: %d %v", resp.StatusCode, b)
	}
	// An unknown app and other roles.
	if resp, _ = e.do(t, "GET", e.orbit+"/apps/nope/moderation", e.owner, nil); resp.StatusCode != 404 {
		t.Fatalf("unknown app: %d", resp.StatusCode)
	}
	viewer := e.member(t, e.owner, e.orbit, "vi@example.com", "viewer")
	if resp, _ = e.do(t, "GET", path, viewer, nil); resp.StatusCode != 200 {
		t.Fatalf("viewer read: %d", resp.StatusCode)
	}
	if resp, _ = e.do(t, "PUT", path, viewer, map[string]any{"provider": "keywords"}); resp.StatusCode != 403 {
		t.Fatalf("viewer write: %d", resp.StatusCode)
	}
	if resp, _ = e.do(t, "POST", path+"/test", viewer, map[string]string{"point": "input", "text": "x"}); resp.StatusCode != 403 {
		t.Fatalf("viewer test: %d", resp.StatusCode)
	}
	if resp, _ = e.do(t, "GET", path, "", nil); resp.StatusCode != 401 {
		t.Fatalf("anonymous: %d", resp.StatusCode)
	}
}

func TestLogsMarkAndFilterModeratedRuns(t *testing.T) {
	e := newEnvModEnv(t)
	id := e.newFlow(t, "flow")
	// The starter flow copies its "text" input to "result".
	if resp, b := e.do(t, "PUT", e.orbit+"/apps/"+id+"/moderation", e.owner, map[string]any{"input": true, "provider": "keywords",
		"keywords": []string{"banned"}, "preset": "Blocked by policy."}); resp.StatusCode != 200 {
		t.Fatalf("put: %d %v", resp.StatusCode, b)
	}
	runFlow := func(text string) string {
		r, _ := http.NewRequest("POST", e.srv.URL+e.orbit+"/flows/"+id+"/run", strings.NewReader(rawJSON(map[string]any{"inputs": map[string]string{"text": text}})))
		r.Header.Set("Authorization", "Bearer "+e.owner)
		r.Header.Set("Content-Type", "application/json")
		resp, err := e.client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return string(out)
	}
	if out := runFlow("a banned word"); !strings.Contains(out, "Blocked by policy.") {
		t.Fatalf("flagged run: %s", out)
	}
	if out := runFlow("a fine text"); !strings.Contains(out, "a fine text") {
		t.Fatalf("clean run: %s", out)
	}
	_, all := e.do(t, "GET", e.orbit+"/insights/logs", e.owner, nil)
	if n := len(all["data"].([]any)); n != 2 {
		t.Fatalf("%d logs", n)
	}
	_, only := e.do(t, "GET", e.orbit+"/insights/logs?moderated=1", e.owner, nil)
	list := only["data"].([]any)
	if len(list) != 1 {
		t.Fatalf("filtered logs: %v", only)
	}
	row := list[0].(map[string]any)
	if row["moderated"] != "input" || row["moderation_note"] != "keyword: banned" || row["status"] != "succeeded" {
		t.Fatalf("row %v", row)
	}
	clean := all["data"].([]any)
	var marked int
	for _, r := range clean {
		if r.(map[string]any)["moderated"] != nil {
			marked++
		}
	}
	if marked != 1 {
		t.Fatalf("%d marked rows among %v", marked, clean)
	}
}
