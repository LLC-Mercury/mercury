package httpapi

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mercury/internal/connector"
	"mercury/internal/egress"
	"mercury/internal/secrets"
	"mercury/internal/testenv"
)

type pluginEnv struct {
	*env
	ann, orbit string
	wasm       []byte
	dir        string // where the connector keeps plugin files
}

func newPluginEnv(t *testing.T) *pluginEnv {
	t.Helper()
	testenv.SkipWasmUnderRace(t)
	wasm, err := os.ReadFile(filepath.Join("..", "..", "plugins", "examples", "extismtest", "extismtest.wasm"))
	if err != nil {
		t.Skip("sample plugin is not built")
	}
	pe := &pluginEnv{wasm: wasm}
	var kr *secrets.Keyring
	dir := t.TempDir()
	pe.dir = dir
	pe.env = newEnv(t, func(d *Deps) {
		key := make([]byte, 32)
		rand.Read(key)
		kr, _ = secrets.NewKeyring(key)
		d.TrustProxy = true
		d.Connectors = connector.New(d.DB, kr, d.Identity, egress.NewClient(egress.Options{}),
			connector.Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Plugins: connector.PluginOptions{Dir: dir}})
		t.Cleanup(d.Connectors.Close)
	})
	pe.ann, pe.orbit = pe.signUp(t, "ann@example.com")
	dek, _ := kr.NewWrappedDEK()
	if _, err := pe.db.W.Exec(`UPDATE secrets_keys SET wrapped_dek = ?`, dek); err != nil {
		t.Fatal(err)
	}
	return pe
}

// install uploads the fixture and connects it with a greeting.
func (pe *pluginEnv) install(t *testing.T) string {
	t.Helper()
	resp, up := pe.uploadWasm(t, pe.orbit, pe.ann, "extismtest.wasm", pe.wasm)
	if resp.StatusCode != 201 {
		t.Fatalf("upload: %d %v", resp.StatusCode, up)
	}
	resp, c := pe.do(t, "POST", pe.orbit+"/connectors", pe.ann, map[string]any{"kind": "plugin", "name": "Fixture",
		"config": map[string]any{"plugin_sha": up["sha256"]}, "spec": mustJSON(up["manifest"]), "env": map[string]string{"greeting": "hi"}})
	if resp.StatusCode != 201 {
		t.Fatalf("create: %d %v", resp.StatusCode, c)
	}
	return c["id"].(string)
}

func (pe *pluginEnv) enableEndpoint(t *testing.T, cid, name string) map[string]any {
	t.Helper()
	resp, b := pe.do(t, "POST", pe.orbit+"/plugins/endpoints/"+cid+"/"+name+"/enable", pe.ann, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("enable %s: %d %v", name, resp.StatusCode, b)
	}
	return b
}

// raw sends a request without a body envelope and returns status, headers, body.
func (pe *pluginEnv) raw(t *testing.T, method, path string, body []byte, headers ...string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, pe.srv.URL+path, bytes.NewReader(body))
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := pe.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp, out
}

func (pe *pluginEnv) debugUpload(t *testing.T, key string, wasm []byte, config string) (*http.Response, map[string]any) {
	t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	fw, _ := mw.CreateFormFile("file", "extismtest.wasm")
	fw.Write(wasm)
	if config != "" {
		mw.WriteField("config", config)
	}
	mw.Close()
	req, _ := http.NewRequest("POST", pe.srv.URL+"/api/v1/plugin-debug/upload", &b)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := pe.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	decodeBody(resp.Body, &out)
	return resp, out
}

func (pe *pluginEnv) auditActions(t *testing.T) []string {
	t.Helper()
	_, a := pe.do(t, "GET", pe.orbit+"/audit?limit=200", pe.ann, nil)
	var out []string
	for _, x := range a["data"].([]any) {
		out = append(out, x.(map[string]any)["action"].(string))
	}
	return out
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestPluginEndpointsOverHTTP(t *testing.T) {
	pe := newPluginEnv(t)
	cid := pe.install(t)
	admin := pe.member(t, pe.ann, pe.orbit, "ad@example.com", "admin")
	_ = admin

	// Declared, off, and only admins see them.
	_, list := pe.do(t, "GET", pe.orbit+"/plugins/endpoints", pe.ann, nil)
	if n := len(list["data"].([]any)); n != 6 {
		t.Fatalf("declared: %v", list)
	}
	for _, e := range list["data"].([]any) {
		if e.(map[string]any)["enabled"] == true || e.(map[string]any)["url"] != nil {
			t.Fatalf("on before enabling: %v", e)
		}
	}
	if resp, _ := pe.do(t, "GET", pe.orbit+"/plugins/endpoints", "", nil); resp.StatusCode != 401 {
		t.Fatalf("anonymous: %d", resp.StatusCode)
	}

	echo := pe.enableEndpoint(t, cid, "echo")
	url := echo["url"].(string)
	if !strings.HasPrefix(url, "http://localhost/x/ep_") {
		t.Fatalf("url: %s", url)
	}
	path := url[len("http://localhost"):]

	// Routing and the contract, through the real mux (not under /api, no JSON needed).
	resp, body := pe.raw(t, "POST", path+"/orders/42?a=1&a=2", []byte("raw body"),
		"Content-Type", "application/octet-stream", "X-Signature", "abc", "Cookie", "session=secret")
	if resp.StatusCode != 200 || resp.Header.Get("X-Echo") != "1" || resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("echo: %d %v %s", resp.StatusCode, resp.Header, body)
	}
	var got map[string]any
	json.Unmarshal(body, &got)
	if got["path"] != "/orders/42" || got["body"] != "raw body" || got["signature"] != "abc" || got["greeting"] != "hi" || got["method"] != "POST" || got["cookie"] != "" {
		t.Fatalf("what the plugin saw: %v", got)
	}
	if q := got["query"].(map[string]any)["a"].([]any); len(q) != 2 {
		t.Fatalf("query: %v", got["query"])
	}
	if got["remote_ip"] == "" {
		t.Fatal("no remote ip")
	}
	if resp.Header.Get("Content-Security-Policy") != "default-src 'none'; sandbox" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("headers: %v", resp.Header)
	}
	// A bare token path works too, and the wrong method is 405.
	if resp, _ := pe.raw(t, "POST", path, nil); resp.StatusCode != 200 {
		t.Fatalf("bare: %d", resp.StatusCode)
	}
	if resp, _ := pe.raw(t, "GET", path, nil); resp.StatusCode != 405 || resp.Header.Get("Allow") != "POST" {
		t.Fatalf("method: %d %v", resp.StatusCode, resp.Header)
	}
	// Unknown tokens are 404.
	if resp, _ := pe.raw(t, "POST", "/x/ep_unknown", nil); resp.StatusCode != 404 {
		t.Fatalf("unknown: %d", resp.StatusCode)
	}
	// A plugin cannot set cookies; its status and bytes pass.
	hd := pe.enableEndpoint(t, cid, "headers")["url"].(string)
	resp, body = pe.raw(t, "POST", hd[len("http://localhost"):], nil)
	if resp.StatusCode != 201 || !bytes.Equal(body, []byte{0, 1, 2, 255}) || resp.Header.Get("Set-Cookie") != "" || resp.Header.Get("X-Ok") != "yes" {
		t.Fatalf("headers endpoint: %d %v %v", resp.StatusCode, resp.Header, body)
	}
	// Plugin failures: 500 without the plugin's words, 502 for junk.
	fl := pe.enableEndpoint(t, cid, "fail")["url"].(string)
	if resp, body = pe.raw(t, "POST", fl[len("http://localhost"):], nil); resp.StatusCode != 500 || strings.Contains(string(body), "always fails") {
		t.Fatalf("fail: %d %s", resp.StatusCode, body)
	}
	bad := pe.enableEndpoint(t, cid, "bad")["url"].(string)
	if resp, _ = pe.raw(t, "POST", bad[len("http://localhost"):], nil); resp.StatusCode != 502 {
		t.Fatalf("bad: %d", resp.StatusCode)
	}

	// Body limit: 1 MB.
	if resp, _ := pe.raw(t, "POST", path, bytes.Repeat([]byte("a"), 100<<10)); resp.StatusCode != 200 {
		t.Fatalf("100 KB body: %d", resp.StatusCode)
	}
	if resp, body := pe.raw(t, "POST", path, bytes.Repeat([]byte("a"), (1<<20)+1)); resp.StatusCode != 413 {
		t.Fatalf("over 1 MB: %d %s", resp.StatusCode, body)
	}

	// Calls are logged with status and duration.
	_, calls := pe.do(t, "GET", pe.orbit+"/plugins/endpoints/calls?endpoint="+echo["id"].(string), pe.ann, nil)
	n := len(calls["data"].([]any))
	if n < 3 {
		t.Fatalf("calls: %v", calls)
	}
	first := calls["data"].([]any)[n-1].(map[string]any)
	if first["status"].(float64) != 200 || first["method"] != "POST" || first["duration_ms"] == nil {
		t.Fatalf("call: %v", first)
	}
	// The access log hides the token.
	if redactPath(path) == path || strings.Contains(redactPath(path), "ep_") {
		t.Fatalf("token in the log: %s", redactPath(path))
	}

	// Disable: 404. Enable: the same address. Rotate: a new one.
	if resp, b := pe.do(t, "POST", pe.orbit+"/plugins/endpoints/"+cid+"/echo/disable", pe.ann, nil); resp.StatusCode != 200 || b["enabled"] != false {
		t.Fatalf("disable: %d %v", resp.StatusCode, b)
	}
	if resp, _ := pe.raw(t, "POST", path, nil); resp.StatusCode != 404 {
		t.Fatalf("disabled: %d", resp.StatusCode)
	}
	if again := pe.enableEndpoint(t, cid, "echo"); again["url"] != url {
		t.Fatalf("address changed: %v", again["url"])
	}
	resp, rot := pe.do(t, "POST", pe.orbit+"/plugins/endpoints/"+cid+"/echo/rotate", pe.ann, nil)
	if resp.StatusCode != 200 || rot["url"] == url {
		t.Fatalf("rotate: %d %v", resp.StatusCode, rot)
	}
	if resp, _ := pe.raw(t, "POST", path, nil); resp.StatusCode != 404 {
		t.Fatalf("old address after rotate: %d", resp.StatusCode)
	}
	if resp, _ := pe.raw(t, "POST", rot["url"].(string)[len("http://localhost"):], nil); resp.StatusCode != 200 {
		t.Fatalf("new address: %d", resp.StatusCode)
	}

	// Roles: an editor cannot manage endpoints (admins only).
	if resp, _ := pe.do(t, "POST", pe.orbit+"/plugins/endpoints/"+cid+"/echo/rotate", pe.member(t, pe.ann, pe.orbit, "ed@example.com", "editor"), nil); resp.StatusCode != 403 {
		t.Fatalf("editor rotate: %d", resp.StatusCode)
	}
	if resp, _ := pe.do(t, "POST", pe.orbit+"/plugins/endpoints/"+cid+"/nosuch/enable", pe.ann, nil); resp.StatusCode != 404 {
		t.Fatalf("undeclared: %d", resp.StatusCode)
	}

	// Enabling, disabling and rotating are audited.
	acts := pe.auditActions(t)
	for _, want := range []string{"plugin.endpoint_enable", "plugin.endpoint_disable", "plugin.endpoint_rotate"} {
		if !containsStr(acts, want) {
			t.Errorf("audit lacks %s: %v", want, acts)
		}
	}
}

func TestPluginEndpointRateLimit(t *testing.T) {
	pe := newPluginEnv(t)
	cid := pe.install(t)
	url := pe.enableEndpoint(t, cid, "info")["url"].(string)
	path := url[len("http://localhost"):]
	// Disable refills so WASM execution time cannot change the expected burst.
	mux := http.NewServeMux()
	mux.Handle("/x/{token}", pe.s.serveEndpoint(newRateLimiter(0, time.Minute, 20)))
	call := func(method, path string) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(method, path, nil))
		return response
	}
	limited := 0
	for i := 0; i < 26; i++ {
		resp := call("GET", path)
		if resp.Code == 429 {
			limited++
			if resp.Header().Get("Retry-After") == "" {
				t.Fatal("no Retry-After")
			}
		} else if resp.Code != 200 {
			t.Fatalf("call %d: %d", i, resp.Code)
		}
	}
	if limited != 6 {
		t.Fatalf("only %d calls were limited", limited)
	}
	// Another endpoint has its own budget.
	other := pe.enableEndpoint(t, cid, "echo")["url"].(string)
	if resp := call("POST", other[len("http://localhost"):]); resp.Code != 200 {
		t.Fatalf("other endpoint: %d", resp.Code)
	}
}

func TestPluginEndpointIPPolicy(t *testing.T) {
	pe := newPluginEnv(t)
	cid := pe.install(t)
	ep := pe.enableEndpoint(t, cid, "info")
	path := ep["url"].(string)[len("http://localhost"):]
	xff := func(ip string) []string { return []string{"X-Forwarded-For", ip} }
	status := func(ip string) int {
		resp, _ := pe.raw(t, "GET", path, nil, xff(ip)...)
		return resp.StatusCode
	}
	if status("198.51.100.1") != 200 {
		t.Fatal("open endpoint refused")
	}
	pid := createPolicy(t, pe.env, pe.orbit, pe.ann, "Partner", "203.0.113.0/24")
	got := setPoint(t, pe.env, pe.orbit, ep["id"].(string), "endpoint", pe.ann, pid)
	if got == nil {
		t.Fatal("no answer")
	}
	if c := status("198.51.100.1"); c != 403 {
		t.Fatalf("outside the policy: %d", c)
	}
	if c := status("203.0.113.9"); c != 200 {
		t.Fatalf("inside the policy: %d", c)
	}
	// A policy on an endpoint only offers the endpoint access point; an
	// assistant's points do not apply to it.
	if resp, _ := pe.do(t, "PUT", pe.orbit+"/apps/"+ep["id"].(string)+"/ip-policies/web", pe.ann, map[string]any{"policy_ids": []string{}}); resp.StatusCode != 422 {
		t.Fatalf("web on an endpoint: %d", resp.StatusCode)
	}
	// The policy list shows where it is used.
	_, pl := pe.do(t, "GET", pe.orbit+"/ip-policies", pe.ann, nil)
	use := pl["data"].([]any)[0].(map[string]any)["used_by"].([]any)
	if len(use) != 1 || use[0].(map[string]any)["app_kind"] != "endpoint" || use[0].(map[string]any)["access_point"] != "endpoint" {
		t.Fatalf("used_by: %v", use)
	}
	// Rotating keeps the guard, since the endpoint is the same.
	_, rot := pe.do(t, "POST", pe.orbit+"/plugins/endpoints/"+cid+"/info/rotate", pe.ann, nil)
	np := rot["url"].(string)[len("http://localhost"):]
	if resp, _ := pe.raw(t, "GET", np, nil, xff("198.51.100.1")...); resp.StatusCode != 403 {
		t.Fatalf("after rotate: %d", resp.StatusCode)
	}
	if resp, _ := pe.raw(t, "GET", np, nil, xff("203.0.113.9")...); resp.StatusCode != 200 {
		t.Fatalf("after rotate, inside: %d", resp.StatusCode)
	}
	// Removing the policy opens the endpoint again.
	setPoint(t, pe.env, pe.orbit, ep["id"].(string), "endpoint", pe.ann)
	if resp, _ := pe.raw(t, "GET", np, nil, xff("198.51.100.1")...); resp.StatusCode != 200 {
		t.Fatalf("after removing: %d", resp.StatusCode)
	}
}

func TestPluginDebugOverHTTP(t *testing.T) {
	pe := newPluginEnv(t)
	debugURL := pe.orbit + "/plugins/debug"
	mem := pe.member(t, pe.ann, pe.orbit, "m@example.com", "admin")

	// Off by default.
	if resp, b := pe.do(t, "POST", debugURL+"/keys", pe.ann, map[string]any{"name": "laptop"}); resp.StatusCode != 403 || errCode(b) != "debug_off" {
		t.Fatalf("debug off: %d %v", resp.StatusCode, b)
	}
	pe.do(t, "PUT", pe.orbit+"/plugin-settings", pe.ann, map[string]string{"install_policy": "admins", "debug_policy": "admins"})

	// An admin makes a key; the secret is in this answer only.
	resp, b := pe.do(t, "POST", debugURL+"/keys", mem, map[string]any{"name": "laptop", "hours": 24})
	if resp.StatusCode != 201 {
		t.Fatalf("create key: %d %v", resp.StatusCode, b)
	}
	secret := b["secret"].(string)
	keyID := b["key"].(map[string]any)["id"].(string)
	_, state := pe.do(t, "GET", debugURL, pe.ann, nil)
	if strings.Contains(mustJSON(state), secret) || len(state["keys"].([]any)) != 1 {
		t.Fatalf("state: %v", state)
	}
	// Three active keys at most.
	for i := 0; i < 2; i++ {
		if resp, _ := pe.do(t, "POST", debugURL+"/keys", pe.ann, map[string]any{"name": "k"}); resp.StatusCode != 201 {
			t.Fatalf("key %d: %d", i, resp.StatusCode)
		}
	}
	if resp, b := pe.do(t, "POST", debugURL+"/keys", pe.ann, map[string]any{"name": "four"}); resp.StatusCode != 409 || errCode(b) != "too_many_debug_keys" {
		t.Fatalf("fourth key: %d %v", resp.StatusCode, b)
	}

	// The upload: bad credentials, then the real thing.
	for _, k := range []string{"", "mdk-wrong", "sk-other"} {
		if resp, _ := pe.debugUpload(t, k, pe.wasm, ""); resp.StatusCode != 401 {
			t.Fatalf("key %q: %d", k, resp.StatusCode)
		}
	}
	if resp, _ := pe.debugUpload(t, secret, []byte("not wasm"), ""); resp.StatusCode != 422 {
		t.Fatalf("file scan: %d", resp.StatusCode)
	}
	// The scan logs the refusal like any other plugin upload.
	_, blocked := pe.do(t, "GET", pe.orbit+"/file-scan/blocked", pe.ann, nil)
	if len(blocked["data"].([]any)) != 1 {
		t.Fatalf("blocked: %v", blocked)
	}
	resp, up := pe.debugUpload(t, secret, pe.wasm, `{"greeting":"yo"}`)
	if resp.StatusCode != 201 || up["replaced"] != false || len(up["tools"].([]any)) != 8 {
		t.Fatalf("debug upload: %d %v", resp.StatusCode, up)
	}
	cid := up["connector_id"].(string)
	if resp, up = pe.debugUpload(t, secret, pe.wasm, ""); resp.StatusCode != 201 || up["replaced"] != true || up["connector_id"] != cid {
		t.Fatalf("re-upload: %d %v", resp.StatusCode, up)
	}

	// It is in the tool list, marked, for every member.
	viewer := pe.member(t, pe.ann, pe.orbit, "v@example.com", "viewer")
	var found map[string]any
	_, cl := pe.do(t, "GET", pe.orbit+"/connectors", viewer, nil)
	for _, x := range cl["data"].([]any) {
		if x.(map[string]any)["id"] == cid {
			found = x.(map[string]any)
		}
	}
	if found == nil || found["debug"] != true {
		t.Fatalf("not listed as debug: %v", found)
	}
	// Console try works, and the call and its log show up for admins only.
	if resp, o := pe.do(t, "POST", pe.orbit+"/connectors/"+cid+"/tools/vars/try", pe.ann, map[string]any{"arguments": map[string]any{}}); resp.StatusCode != 200 || o["text"] != "v1" {
		t.Fatalf("try: %d %v", resp.StatusCode, o)
	}
	_, calls := pe.do(t, "GET", debugURL+"/plugins/"+cid+"/calls", mem, nil)
	if c := calls["data"].([]any); len(c) != 1 || !strings.Contains(c[0].(map[string]any)["logs"].(string), "stored") || calls["log_capture"] != true {
		t.Fatalf("calls: %v", calls)
	}
	if resp, _ := pe.do(t, "GET", debugURL+"/plugins/"+cid+"/calls", viewer, nil); resp.StatusCode != 403 {
		t.Fatalf("viewer calls: %d", resp.StatusCode)
	}
	// Normal install paths do not touch it; endpoints cannot be enabled on it.
	if resp, b := pe.do(t, "POST", pe.orbit+"/plugins/endpoints/"+cid+"/echo/enable", pe.ann, nil); resp.StatusCode != 409 || errCode(b) != "debug_plugin_endpoint" {
		t.Fatalf("endpoint on a debug plugin: %d %v", resp.StatusCode, b)
	}
	if resp, _ := pe.do(t, "PATCH", pe.orbit+"/connectors/"+cid, pe.ann, map[string]any{"name": "x"}); resp.StatusCode != 422 {
		t.Fatalf("edit of a debug plugin: %d", resp.StatusCode)
	}

	// Revoking removes the key's plugins at once and stops its uploads.
	if resp, _ := pe.do(t, "DELETE", debugURL+"/keys/"+keyID, viewer, nil); resp.StatusCode != 403 {
		t.Fatalf("viewer revoke: %d", resp.StatusCode)
	}
	if resp, _ := pe.do(t, "DELETE", debugURL+"/keys/"+keyID, mem, nil); resp.StatusCode != 204 {
		t.Fatalf("revoke: %d", resp.StatusCode)
	}
	_, cl = pe.do(t, "GET", pe.orbit+"/connectors", viewer, nil)
	if len(cl["data"].([]any)) != 1 { // the built-in tools only
		t.Fatalf("debug plugin survived: %v", cl)
	}
	if resp, _ := pe.debugUpload(t, secret, pe.wasm, ""); resp.StatusCode != 401 {
		t.Fatalf("upload with a revoked key: %d", resp.StatusCode)
	}
	acts := pe.auditActions(t)
	for _, want := range []string{"plugin.settings_update", "plugin.debug_key_create", "plugin.debug_key_revoke", "plugin.debug_upload"} {
		if !containsStr(acts, want) {
			t.Errorf("audit lacks %s: %v", want, acts)
		}
	}
}

func TestPluginDebugUploadRateLimit(t *testing.T) {
	pe := newPluginEnv(t)
	limited := false
	for i := 0; i < 15; i++ {
		resp, _ := pe.debugUpload(t, "mdk-wrongwrongwrong", []byte("x"), "")
		if resp.StatusCode == 429 {
			limited = true
		}
	}
	if !limited {
		t.Fatal("unknown keys are not rate limited")
	}
}
