package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"mercury/internal/identity"
)

func endpointPlugin(t *testing.T, s *Service, timeoutMS int) *Connector {
	t.Helper()
	up := upload(t, s, sample(t, "extismtest"), nil)
	if len(up.Manifest.Endpoints) != 6 {
		t.Fatalf("endpoints in the manifest: %+v", up.Manifest.Endpoints)
	}
	if timeoutMS > 0 {
		up.Manifest.Permissions.TimeoutMS = timeoutMS
	}
	return createPlugin(t, s, up, map[string]string{"greeting": "hi"})
}

func enable(t *testing.T, s *Service, c *Connector, name string) *EndpointState {
	t.Helper()
	st, err := s.EnableEndpoint(context.Background(), "o1", "admin", c.ID, name)
	if err != nil {
		t.Fatalf("enable %s: %v", name, err)
	}
	if !strings.HasPrefix(st.Token, "ep_") || len(st.Token) < 40 || !st.Enabled {
		t.Fatalf("state: %+v", st)
	}
	return st
}

func callEP(t *testing.T, s *Service, token, method, path, body string) (*EndpointResponse, error) {
	t.Helper()
	resp, _, err := s.Dispatch(context.Background(), token, EndpointRequest{Method: method, Path: path,
		Query: map[string][]string{"a": {"1", "2"}}, Headers: map[string]string{"x-signature": "sig1"}, Body: []byte(body), RemoteIP: "203.0.113.9"})
	return resp, err
}

func TestEndpointManifestValidation(t *testing.T) {
	s := setupPlugins(t, false)
	extism := sample(t, "extismtest")
	for name, m := range map[string]string{
		"missing function": `{"name":"x","tools":[{"name":"greet"}],"endpoints":[{"name":"nope","method":"POST"}]}`,
		"bad name":         `{"name":"x","tools":[{"name":"greet"}],"endpoints":[{"name":"Bad-Name","method":"POST"}]}`,
		"bad method":       `{"name":"x","tools":[{"name":"greet"}],"endpoints":[{"name":"echo","method":"TRACE"}]}`,
		"duplicate":        `{"name":"x","tools":[{"name":"greet"}],"endpoints":[{"name":"echo"},{"name":"echo"}]}`,
	} {
		if _, err := s.UploadPlugin(context.Background(), "o1", "admin", bytes.NewReader(extism), []byte(m)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A plugin of the Mercury ABI has no endpoints.
	m := `{"name":"x","tools":[{"name":"slugify"}],"endpoints":[{"name":"echo","method":"POST"}]}`
	_, err := s.UploadPlugin(context.Background(), "o1", "admin", bytes.NewReader(sample(t, "texttools")), []byte(m))
	var ve *identity.ValidationError
	if !errors.As(err, &ve) || ve.Reason != "endpoints_need_extism" {
		t.Fatalf("mercury abi: %v", err)
	}
	// The method defaults to POST.
	ok := `{"name":"x","tools":[{"name":"greet"}],"endpoints":[{"name":"echo"}]}`
	up, err := s.UploadPlugin(context.Background(), "o1", "admin", bytes.NewReader(extism), []byte(ok))
	if err != nil || up.Manifest.Endpoints[0].Method != "POST" {
		t.Fatalf("default method: %+v %v", up, err)
	}
}

func TestEndpointEnableRoutingAndContract(t *testing.T) {
	s := setupPlugins(t, false)
	c := endpointPlugin(t, s, 0)
	ctx := context.Background()

	// Declared but off: nothing is reachable and no token exists.
	list, err := s.Endpoints(ctx, "o1", "admin")
	if err != nil || len(list) != 6 {
		t.Fatalf("list: %+v %v", list, err)
	}
	for _, e := range list {
		if e.Enabled || e.Token != "" || e.ID != "" {
			t.Fatalf("enabled before anyone asked: %+v", e)
		}
	}
	for _, who := range []string{"editor", "viewer"} {
		if _, err := s.Endpoints(ctx, "o1", who); !errors.Is(err, identity.ErrForbidden) {
			t.Fatalf("%s lists endpoints: %v", who, err)
		}
		if _, err := s.EnableEndpoint(ctx, "o1", who, c.ID, "echo"); !errors.Is(err, identity.ErrForbidden) {
			t.Fatalf("%s enables: %v", who, err)
		}
	}
	if _, err := s.EnableEndpoint(ctx, "o1", "admin", c.ID, "nosuch"); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("undeclared: %v", err)
	}

	st := enable(t, s, c, "echo")
	// The token is stored as a hash and sealed, not in the clear.
	var hash, enc []byte
	if err := s.db.R.QueryRow(`SELECT token_hash, token_enc FROM plugin_endpoints WHERE id = ?`, st.ID).Scan(&hash, &enc); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(hash, []byte(st.Token)) || bytes.Contains(enc, []byte(st.Token)) {
		t.Fatal("token stored in the clear")
	}
	// Asking again gives the same address.
	if again := enable(t, s, c, "echo"); again.Token != st.Token || again.ID != st.ID {
		t.Fatal("enable is not idempotent")
	}
	if list, _ = s.Endpoints(ctx, "o1", "admin"); !endpointEnabled(list, "echo") || endpointEnabled(list, "info") {
		t.Fatalf("list: %+v", list)
	}

	// The contract: method, path, query, headers, base64 body, config.
	resp, err := callEP(t, s, st.Token, "POST", "/orders/42", "hello body")
	if err != nil || resp.Status != 200 || resp.Headers["x-echo"] != "1" || resp.Headers["content-type"] != "application/json" {
		t.Fatalf("echo: %+v %v", resp, err)
	}
	var got struct {
		Method, Path, Body, Signature, Greeting string
		RemoteIP                                string `json:"remote_ip"`
		Query                                   map[string][]string
	}
	if err := json.Unmarshal(resp.Body, &got); err != nil {
		t.Fatalf("body %q: %v", resp.Body, err)
	}
	if got.Method != "POST" || got.Path != "/orders/42" || got.Body != "hello body" || got.Signature != "sig1" ||
		got.Greeting != "hi" || got.RemoteIP != "203.0.113.9" || strings.Join(got.Query["a"], ",") != "1,2" {
		t.Fatalf("request as the plugin saw it: %+v", got)
	}
	// An empty path is "/".
	if resp, _ = callEP(t, s, st.Token, "POST", "", ""); !strings.Contains(string(resp.Body), `"path":"/"`) {
		t.Fatalf("empty path: %s", resp.Body)
	}

	// Method mismatch.
	var me *MethodError
	if _, err := callEP(t, s, st.Token, "GET", "/", ""); !errors.As(err, &me) || me.Allow != "POST" {
		t.Fatalf("method: %v", err)
	}
	// A GET endpoint, and an unknown or malformed token.
	info := enable(t, s, c, "info")
	if resp, err = callEP(t, s, info.Token, "GET", "/", ""); err != nil || string(resp.Body) != "hi" {
		t.Fatalf("info: %+v %v", resp, err)
	}
	for _, tok := range []string{"", "ep_nope", "nope", strings.Repeat("a", 500), info.Token + "x"} {
		if _, err := callEP(t, s, tok, "POST", "/", ""); !errors.Is(err, ErrEndpointNotFound) {
			t.Fatalf("token %q: %v", tok, err)
		}
	}

	// A binary body and a header the plugin may not set.
	hd := enable(t, s, c, "headers")
	resp, err = callEP(t, s, hd.Token, "POST", "/", "")
	if err != nil || resp.Status != 201 || !bytes.Equal(resp.Body, []byte{0, 1, 2, 255}) || resp.Headers["x-ok"] != "yes" {
		t.Fatalf("headers: %+v %v", resp, err)
	}
	if _, bad := resp.Headers["set-cookie"]; bad {
		t.Fatal("a plugin set a cookie")
	}

	// A plugin that fails answers 500 without its message; one that answers
	// with junk is a 502; both are logged with their reason.
	fl := enable(t, s, c, "fail")
	if resp, err = callEP(t, s, fl.Token, "POST", "/", ""); err != nil || resp.Status != 500 || strings.Contains(string(resp.Body), "always fails") {
		t.Fatalf("fail: %+v %v", resp, err)
	}
	bad := enable(t, s, c, "bad")
	if resp, err = callEP(t, s, bad.Token, "POST", "/", ""); err != nil || resp.Status != 502 {
		t.Fatalf("bad: %+v %v", resp, err)
	}

	// Calls are logged with status and duration.
	calls, err := s.EndpointCalls(ctx, "o1", "admin", "", 0)
	if err != nil || len(calls) < 5 {
		t.Fatalf("calls: %+v %v", calls, err)
	}
	byStatus := map[int]bool{}
	for _, cl := range calls {
		byStatus[cl.Status] = true
		if cl.Method == "" || cl.DurationMS < 0 {
			t.Fatalf("call: %+v", cl)
		}
	}
	if !byStatus[200] || !byStatus[500] || !byStatus[502] || !byStatus[201] {
		t.Fatalf("statuses logged: %v", byStatus)
	}
	one, _ := s.EndpointCalls(ctx, "o1", "admin", st.ID, 10)
	if len(one) != 2 {
		t.Fatalf("calls of echo: %+v", one)
	}
	for _, cl := range calls {
		if cl.Status == 500 && !strings.Contains(cl.Error, "always fails") {
			t.Fatalf("the reason is not logged: %+v", cl)
		}
	}
	if _, err := s.EndpointCalls(ctx, "o1", "editor", "", 0); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("editor calls: %v", err)
	}
}

func endpointEnabled(list []EndpointState, name string) bool {
	for _, e := range list {
		if e.Name == name {
			return e.Enabled
		}
	}
	return false
}

func TestEndpointDisableRotateAndRemoval(t *testing.T) {
	s := setupPlugins(t, false)
	c := endpointPlugin(t, s, 0)
	ctx := context.Background()
	st := enable(t, s, c, "echo")

	// Disabled: 404, and the same address comes back when enabled again.
	if _, err := s.DisableEndpoint(ctx, "o1", "editor", c.ID, "echo"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("editor disables: %v", err)
	}
	if _, err := s.DisableEndpoint(ctx, "o1", "admin", c.ID, "echo"); err != nil {
		t.Fatal(err)
	}
	if _, err := callEP(t, s, st.Token, "POST", "/", ""); !errors.Is(err, ErrEndpointNotFound) {
		t.Fatalf("disabled endpoint answered: %v", err)
	}
	if list, _ := s.Endpoints(ctx, "o1", "admin"); endpointEnabled(list, "echo") {
		t.Fatal("still listed as enabled")
	}
	if back := enable(t, s, c, "echo"); back.Token != st.Token {
		t.Fatal("the address changed on re-enable")
	}
	if _, err := callEP(t, s, st.Token, "POST", "/", ""); err != nil {
		t.Fatalf("after re-enable: %v", err)
	}

	// Rotating: the old address stops, the new one works.
	if _, err := s.RotateEndpoint(ctx, "o1", "viewer", c.ID, "echo"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer rotates: %v", err)
	}
	if _, err := s.RotateEndpoint(ctx, "o1", "admin", c.ID, "info"); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("rotate of an endpoint never enabled: %v", err)
	}
	rot, err := s.RotateEndpoint(ctx, "o1", "admin", c.ID, "echo")
	if err != nil || rot.Token == st.Token || rot.ID != st.ID || rot.RotatedAt == nil {
		t.Fatalf("rotate: %+v %v", rot, err)
	}
	if _, err := callEP(t, s, st.Token, "POST", "/", ""); !errors.Is(err, ErrEndpointNotFound) {
		t.Fatalf("old address still works: %v", err)
	}
	if _, err := callEP(t, s, rot.Token, "POST", "/", ""); err != nil {
		t.Fatalf("new address: %v", err)
	}
	if list, _ := s.Endpoints(ctx, "o1", "admin"); !endpointEnabled(list, "echo") {
		t.Fatal("rotation switched it off")
	}

	// Deleting the plugin removes its endpoints, calls and IP policy links.
	if _, err := s.db.W.Exec(`INSERT INTO ip_policies(id, orbit_id, name, entries_json, created_by, created_at, updated_at) VALUES ('p1', 'o1', 'p', '[]', 'x', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.W.Exec(`INSERT INTO ip_policy_apps(policy_id, app_id, orbit_id, access_point, created_at) VALUES ('p1', ?, 'o1', 'endpoint', 0)`, st.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "o1", "admin", c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := callEP(t, s, rot.Token, "POST", "/", ""); !errors.Is(err, ErrEndpointNotFound) {
		t.Fatalf("endpoint of a deleted plugin: %v", err)
	}
	var n int
	s.db.R.QueryRow(`SELECT (SELECT COUNT(*) FROM plugin_endpoints) + (SELECT COUNT(*) FROM plugin_endpoint_calls) + (SELECT COUNT(*) FROM ip_policy_apps)`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d rows left behind", n)
	}
}

// An endpoint a newer version of the plugin no longer declares stops working
// and is forgotten.
func TestEndpointRemovedByNewVersion(t *testing.T) {
	s := setupPlugins(t, false)
	c := endpointPlugin(t, s, 0)
	ctx := context.Background()
	st := enable(t, s, c, "echo")
	m := `{"name":"Extism test plugin","tools":[{"name":"greet"}],"endpoints":[{"name":"info","method":"GET"}]}`
	if _, err := s.Update(ctx, "o1", "admin", c.ID, Input{Name: c.Name, Config: Config{PluginSHA: c.Config.PluginSHA}, Spec: m}); err != nil {
		t.Fatal(err)
	}
	if _, err := callEP(t, s, st.Token, "POST", "/", ""); !errors.Is(err, ErrEndpointNotFound) {
		t.Fatalf("removed endpoint answered: %v", err)
	}
	list, _ := s.Endpoints(ctx, "o1", "admin")
	if len(list) != 1 || list[0].Name != "info" {
		t.Fatalf("list: %+v", list)
	}
	var n int
	s.db.R.QueryRow(`SELECT COUNT(*) FROM plugin_endpoints`).Scan(&n)
	if n != 0 {
		t.Fatalf("stale endpoint rows: %d", n)
	}
}

func TestEndpointTimeoutAndSandbox(t *testing.T) {
	s := setupPlugins(t, false)
	c := endpointPlugin(t, s, 400)
	st := enable(t, s, c, "spin")
	start := time.Now()
	_, err := callEP(t, s, st.Token, "POST", "/", "")
	var f *Failure
	if !errors.As(err, &f) || f.Code != "plugin_timeout" {
		t.Fatalf("spin: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %s", d)
	}
	calls, _ := s.EndpointCalls(context.Background(), "o1", "admin", st.ID, 5)
	if len(calls) != 1 || calls[0].Status != http.StatusGatewayTimeout {
		t.Fatalf("timeout not logged: %+v", calls)
	}
	// The next call is fine.
	echo := enable(t, s, c, "echo")
	if _, err := callEP(t, s, echo.Token, "POST", "/", ""); err != nil {
		t.Fatalf("after timeout: %v", err)
	}
}

func TestParseEndpointResponse(t *testing.T) {
	good, err := parseEndpointResponse([]byte(`{"headers":{"X-A":"b","Set-Cookie":"c=d","Content-Length":"9","Content-Security-Policy":"x","x-bad":"a\nb"},"body":"hi"}`))
	if err != nil || good.Status != 200 || string(good.Body) != "hi" || good.Headers["x-a"] != "b" || len(good.Headers) != 1 {
		t.Fatalf("good: %+v %v", good, err)
	}
	if r, _ := parseEndpointResponse([]byte(`{"status":204,"body":"ignored"}`)); len(r.Body) != 0 {
		t.Fatalf("204 with a body: %+v", r)
	}
	for _, bad := range []string{``, `nope`, `{"status":99}`, `{"status":700}`, `{"body_base64":"!!!"}`, `{"body":"` + strings.Repeat("a", 3<<20) + `"}`} {
		if _, err := parseEndpointResponse([]byte(bad)); err == nil {
			t.Errorf("accepted %.40q", bad)
		}
	}
}
