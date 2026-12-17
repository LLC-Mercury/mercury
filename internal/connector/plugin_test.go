package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mercury/internal/egress"
	"mercury/internal/identity"
	"mercury/internal/testenv"
)

// The sample plugins are built by plugins/build.sh and committed.
func sample(t *testing.T, name string) []byte {
	t.Helper()
	testenv.SkipWasmUnderRace(t) // loading a 4 MB plugin runs past the 10 s plugin limit
	b, err := os.ReadFile(filepath.Join("..", "..", "plugins", "examples", name, name+".wasm"))
	if err != nil {
		t.Skipf("sample plugin %s is not built: %v", name, err)
	}
	return b
}

// setupPlugins is setup with plugins on. When reachPrivate is set the plugins'
// HTTP client may reach loopback (a test-only allowance for httptest servers).
func setupPlugins(t *testing.T, reachPrivate bool) *Service {
	t.Helper()
	s, _ := setup(t, true)
	s.plug = newPluginRT(0)
	s.plugDir = t.TempDir()
	s.plugClient = egress.NewClient(egress.Options{}) // what Options.Public is in production
	if reachPrivate {
		s.plugClient = egress.NewClient(egress.Options{AllowPrivate: true})
	}
	t.Cleanup(func() { s.plug.close(context.Background()) })
	return s
}

func upload(t *testing.T, s *Service, wasm []byte, manifest []byte) *PluginUpload {
	t.Helper()
	up, err := s.UploadPlugin(context.Background(), "o1", "admin", bytes.NewReader(wasm), manifest)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	return up
}

func createPlugin(t *testing.T, s *Service, up *PluginUpload, env map[string]string) *Connector {
	t.Helper()
	spec, _ := json.Marshal(up.Manifest)
	c, err := s.Create(context.Background(), "o1", "admin", Input{Kind: KindPlugin, Name: up.Manifest.Name,
		Config: Config{PluginSHA: up.SHA256}, Spec: string(spec), Env: env})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	return c
}

func tryTool(t *testing.T, s *Service, id, tool, args string) *Output {
	t.Helper()
	out, err := s.Try(context.Background(), "o1", "editor", id, tool, json.RawMessage(args))
	if err != nil {
		t.Fatalf("try %s: %v", tool, err)
	}
	return out
}

func TestPluginDescribeAndCall(t *testing.T) {
	s := setupPlugins(t, false)
	up := upload(t, s, sample(t, "texttools"), nil) // manifest comes from describe
	if up.Manifest.Name != "Text tools" || len(up.Manifest.Tools) != 6 || len(up.SHA256) != 64 {
		t.Fatalf("manifest: %+v", up)
	}
	if up.Manifest.Permissions.Config[0].Key != "token" || !up.Manifest.Permissions.Config[0].Secret {
		t.Fatalf("permissions: %+v", up.Manifest.Permissions)
	}
	c := createPlugin(t, s, up, map[string]string{"token": "sk-very-secret-token"})
	if c.Kind != KindPlugin || len(c.Tools) != 6 || c.Plugin == nil || !c.HasSecret || c.SecretHint != "" {
		t.Fatalf("connector: %+v", c)
	}
	if got := strings.Join(c.Config.ConfigKeys, ","); got != "token" {
		t.Fatalf("config keys %q", got)
	}
	// The blob lives under its hash.
	if _, err := os.Stat(s.pluginPath(up.SHA256)); err != nil {
		t.Fatal(err)
	}

	out := tryTool(t, s, c.ID, "word_count", `{"text":"привет мир\nещё строка"}`)
	var wc map[string]int
	if err := json.Unmarshal([]byte(out.Text), &wc); err != nil || out.IsError || wc["words"] != 4 || wc["lines"] != 2 || wc["characters"] != 21 {
		t.Fatalf("word_count: %+v %v", out, err)
	}
	if !strings.Contains(out.Logs, "counting") {
		t.Fatalf("logs not captured: %q", out.Logs)
	}
	if out := tryTool(t, s, c.ID, "slugify", `{"text":"Привет, Мир! Hello  World"}`); out.Text != "privet-mir-hello-world" {
		t.Fatalf("slugify: %+v", out)
	}
	if out := tryTool(t, s, c.ID, "extract_emails", `{"text":"write to Ann@Example.com, bob.k@mail.ru or ann@example.com; not a@b"}`); out.Text != `["ann@example.com","bob.k@mail.ru"]` {
		t.Fatalf("emails: %+v", out)
	}

	// The manifest wins over describe when both exist, and the module must load.
	if _, err := s.UploadPlugin(context.Background(), "o1", "admin", strings.NewReader("not wasm at all"), nil); err == nil {
		t.Fatal("a non-wasm file was accepted")
	}
	if _, err := s.UploadPlugin(context.Background(), "o1", "admin", bytes.NewReader([]byte("\x00asm\x01\x00\x00\x00junk")), []byte(`{"name":"x","tools":[{"name":"t"}]}`)); err == nil {
		t.Fatal("a broken module was accepted")
	}
	if _, err := s.UploadPlugin(context.Background(), "o1", "viewer", bytes.NewReader(sample(t, "texttools")), nil); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer upload: %v", err)
	}

	// Deleting the connector keeps the module while the orbit's upload
	// record lasts; once the record is gone, a delete removes it.
	if err := s.Delete(context.Background(), "o1", "admin", c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.pluginPath(up.SHA256)); err != nil {
		t.Fatalf("module removed while its upload record lasts: %v", err)
	}
	c = createPlugin(t, s, up, map[string]string{"token": "t0k3n"})
	if _, err := s.db.W.Exec(`DELETE FROM plugin_uploads`); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(context.Background(), "o1", "admin", c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.pluginPath(up.SHA256)); !os.IsNotExist(err) {
		t.Fatalf("unused module kept after delete: %v", err)
	}
}

func TestPluginTimeoutKillsBusyLoop(t *testing.T) {
	s := setupPlugins(t, false)
	up := upload(t, s, sample(t, "texttools"), nil)
	up.Manifest.Permissions.TimeoutMS = 400
	c := createPlugin(t, s, up, map[string]string{"token": "t0k3n"})
	start := time.Now()
	out := tryTool(t, s, c.ID, "spin", `{}`)
	if !out.IsError || !strings.Contains(out.Text, "ran longer than") {
		t.Fatalf("spin: %+v", out)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %s", d)
	}
	// The next call is unaffected.
	if out := tryTool(t, s, c.ID, "slugify", `{"text":"ok"}`); out.Text != "ok" || out.IsError {
		t.Fatalf("after timeout: %+v", out)
	}
}

func TestPluginMemoryCap(t *testing.T) {
	s := setupPlugins(t, false)
	up := upload(t, s, sample(t, "texttools"), nil)
	up.Manifest.Permissions.MaxMemoryPages = 512 // 32 MiB
	c := createPlugin(t, s, up, map[string]string{"token": "t0k3n"})
	if out := tryTool(t, s, c.ID, "grow", `{"mb":2}`); out.IsError {
		t.Fatalf("small allocation failed: %+v", out)
	}
	out := tryTool(t, s, c.ID, "grow", `{"mb":200}`)
	if !out.IsError || !strings.Contains(out.Text, "plugin_") {
		t.Fatalf("200 MB inside 32 MiB: %+v", out)
	}
	// A module that needs more memory than the cap does not load at all.
	up.Manifest.Permissions.MaxMemoryPages = 4
	spec, _ := json.Marshal(up.Manifest)
	small, err := s.Create(context.Background(), "o1", "admin", Input{Kind: KindPlugin, Name: "small", Config: Config{PluginSHA: up.SHA256}, Spec: string(spec),
		Env: map[string]string{"token": "t0k3n"}})
	if err != nil {
		t.Fatal(err)
	}
	if out := tryTool(t, s, small.ID, "slugify", `{"text":"x"}`); !out.IsError {
		t.Fatalf("4 pages: %+v", out)
	}
}

func TestPluginHTTPAllowedAndDenied(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.Header.Get("X-Api-Key") != "key-123456" {
			w.WriteHeader(401)
			return
		}
		w.Write([]byte("hello from " + r.URL.Path))
	}))
	defer srv.Close()
	host := strings.Split(strings.TrimPrefix(srv.URL, "http://"), ":")[0] // 127.0.0.1

	manifest := func(hosts ...string) []byte {
		m := map[string]any{"name": "HTTP fetch", "tools": []map[string]any{{"name": "fetch", "description": "d"}},
			"permissions": map[string]any{"hosts": hosts, "config": []map[string]any{{"key": "api_key", "secret": true}}}}
		b, _ := json.Marshal(m)
		return b
	}

	// A test-only allowance lets the plugin client reach the loopback server;
	// the manifest still has to list the host.
	s := setupPlugins(t, true)
	up := upload(t, s, sample(t, "httpget"), manifest(host))
	c := createPlugin(t, s, up, map[string]string{"api_key": "key-123456"})
	out := tryTool(t, s, c.ID, "fetch", `{"url":"`+srv.URL+`/page"}`)
	if out.IsError || !strings.Contains(out.Text, "hello from /page") || !strings.Contains(out.Text, `"status":200`) {
		t.Fatalf("allowed host: %+v", out)
	}
	if !strings.Contains(out.Logs, "GET ") {
		t.Fatalf("logs: %q", out.Logs)
	}
	before := hits
	out = tryTool(t, s, c.ID, "fetch", `{"url":"http://not-allowed.example.net/x"}`)
	if !out.IsError || !strings.Contains(out.Text, "not in the plugin's allowed hosts") {
		t.Fatalf("disallowed host: %+v", out)
	}
	out = tryTool(t, s, c.ID, "fetch", `{"url":"http://localhost:`+strings.Split(srv.URL, ":")[2]+`/x"}`)
	if !out.IsError || hits != before {
		t.Fatalf("localhost is another host than 127.0.0.1: %+v hits %d->%d", out, before, hits)
	}

	// Without the allowance the public client refuses private addresses even
	// when the manifest lists them.
	s2 := setupPlugins(t, false)
	up2 := upload(t, s2, sample(t, "httpget"), manifest(host))
	c2 := createPlugin(t, s2, up2, map[string]string{"api_key": "key-123456"})
	before = hits
	out = tryTool(t, s2, c2.ID, "fetch", `{"url":"`+srv.URL+`/page"}`)
	if !out.IsError || !strings.Contains(out.Text, "private network") || hits != before {
		t.Fatalf("private address: %+v", out)
	}
}

func TestPluginHostMatch(t *testing.T) {
	list := []string{"api.example.com", "*.example.org"}
	for host, want := range map[string]bool{"api.example.com": true, "API.example.com.": true, "example.com": false, "x.api.example.com": false,
		"a.example.org": true, "a.b.example.org": true, "example.org": false, "evilexample.org": false} {
		if got := hostMatch(list, host); got != want {
			t.Errorf("%s: %v", host, got)
		}
	}
}

func TestPluginSecretsPassedAndHidden(t *testing.T) {
	s := setupPlugins(t, false)
	up := upload(t, s, sample(t, "texttools"), nil)
	c := createPlugin(t, s, up, map[string]string{"token": "sk-very-secret-token"})
	// "fail" echoes the config value in its result and in its log: it must
	// have arrived (the message is built from it) and must be hidden.
	out := tryTool(t, s, c.ID, "fail", `{}`)
	if !out.IsError || !strings.Contains(out.Text, "token=[secret]") {
		t.Fatalf("secret reached the result: %+v", out)
	}
	if strings.Contains(out.Text, "sk-very") || strings.Contains(out.Logs, "sk-very") {
		t.Fatalf("secret leaked: %+v", out)
	}
	// Stored sealed, never in the listing.
	list, _ := s.List(context.Background(), "o1", "admin")
	b, _ := json.Marshal(list)
	if strings.Contains(string(b), "sk-very") {
		t.Fatal("secret in the listing")
	}
	var raw []byte
	s.db.R.QueryRow(`SELECT enc_auth FROM connectors WHERE id = ?`, c.ID).Scan(&raw)
	if len(raw) == 0 || bytes.Contains(raw, []byte("sk-very")) {
		t.Fatal("secret not sealed")
	}
	// A required setting must be given; unknown ones are refused.
	up.Manifest.Permissions.Config[0].Required = true
	spec, _ := json.Marshal(up.Manifest)
	_, err := s.Create(context.Background(), "o1", "admin", Input{Kind: KindPlugin, Name: "x", Config: Config{PluginSHA: up.SHA256}, Spec: string(spec)})
	var ve *identity.ValidationError
	if !errors.As(err, &ve) || ve.Field != "env" {
		t.Fatalf("missing required setting: %v", err)
	}
	if _, err := s.Update(context.Background(), "o1", "admin", c.ID, Input{Env: map[string]string{"nope": "1"}}); err == nil {
		t.Fatal("unknown setting accepted")
	}
	// Updating one value keeps the others and the module.
	c2, err := s.Update(context.Background(), "o1", "admin", c.ID, Input{Name: c.Name, Env: map[string]string{"token": "another-token-9"}})
	if err != nil || c2.Config.PluginSHA != up.SHA256 {
		t.Fatalf("update: %v %+v", err, c2)
	}
	if out := tryTool(t, s, c.ID, "fail", `{}`); strings.Contains(out.Text, "another") || !strings.Contains(out.Text, "[secret]") {
		t.Fatalf("after update: %+v", out)
	}
}

// An assistant or flow reaches a plugin tool through Bind, like any connector.
func TestPluginThroughBind(t *testing.T) {
	s := setupPlugins(t, false)
	up := upload(t, s, sample(t, "texttools"), nil)
	c := createPlugin(t, s, up, map[string]string{"token": "tok-en-123"})
	// Turn one tool off: agents must not see it.
	off := []string{"spin", "grow", "fail"}
	if _, err := s.Update(context.Background(), "o1", "admin", c.ID, Input{Name: c.Name, Off: off}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tools, err := s.Bind(ctx, "o1", []Ref{{Connector: Builtin, Tools: []string{"calculator"}}, {Connector: c.ID}})
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]Bound{}
	for _, b := range tools {
		names[b.Name] = b
	}
	if len(names) != 4 || names["spin"].Run != nil || names["slugify"].Run == nil {
		t.Fatalf("bound: %v", names)
	}
	b := names["extract_emails"]
	if !b.ReadOnly || b.ConnectorName != "Text tools" || !strings.Contains(string(b.Parameters), `"text"`) {
		t.Fatalf("bound tool: %+v", b)
	}
	out, err := b.Run(ctx, json.RawMessage(`{"text":"me@x.org"}`))
	if err != nil || out.Text != `["me@x.org"]` {
		t.Fatalf("run: %+v %v", out, err)
	}
	// A deadline from the caller stops a plugin too.
	up.Manifest.Permissions.TimeoutMS = 60000
	cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	spin, _ := s.pluginWasm(up.SHA256)
	_, err = s.plug.run(cctx, &pluginRun{wasm: spin, export: "call", input: []byte(`{"tool":"spin","arguments":{},"config":{}}`),
		pages: 512, timeout: time.Minute, client: s.plugClient})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("caller deadline: %v", err)
	}
}

func TestPluginManifestValidation(t *testing.T) {
	good := `{"name":"n","tools":[{"name":"t","description":"d"}]}`
	m, err := ParsePluginManifest([]byte(good))
	if err != nil || m.Permissions.MaxMemoryPages != 256 || m.Permissions.TimeoutMS != 10000 || !strings.Contains(string(m.Tools[0].InputSchema), "object") {
		t.Fatalf("defaults: %+v %v", m, err)
	}
	for name, bad := range map[string]string{
		"no tools":     `{"name":"n","tools":[]}`,
		"bad tool":     `{"name":"n","tools":[{"name":"a b"}]}`,
		"dup tool":     `{"name":"n","tools":[{"name":"a"},{"name":"a"}]}`,
		"host scheme":  `{"name":"n","tools":[{"name":"a"}],"permissions":{"hosts":["https://x.com"]}}`,
		"host port":    `{"name":"n","tools":[{"name":"a"}],"permissions":{"hosts":["x.com:80"]}}`,
		"big memory":   `{"name":"n","tools":[{"name":"a"}],"permissions":{"max_memory_pages":5000}}`,
		"long timeout": `{"name":"n","tools":[{"name":"a"}],"permissions":{"timeout_ms":120000}}`,
		"bad key":      `{"name":"n","tools":[{"name":"a"}],"permissions":{"config":[{"key":"1x"}]}}`,
		"schema":       `{"name":"n","tools":[{"name":"a","input_schema":[1]}]}`,
		"not json":     `nope`,
	} {
		if _, err := ParsePluginManifest([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func addOrbit(t *testing.T, s *Service, id string) {
	t.Helper()
	dek, _ := s.keys.NewWrappedDEK()
	s.db.W.Exec(`INSERT INTO orbits(id, name, created_at) VALUES (?, 'Other', 0)`, id)
	if _, err := s.db.W.Exec(`INSERT INTO secrets_keys(orbit_id, wrapped_dek, created_at) VALUES (?, ?, 0)`, id, dek); err != nil {
		t.Fatal(err)
	}
}

func TestPluginNotSharedAcrossOrbits(t *testing.T) {
	s := setupPlugins(t, false)
	addOrbit(t, s, "o2")
	up := upload(t, s, sample(t, "texttools"), nil) // uploaded by o1
	spec, _ := json.Marshal(up.Manifest)
	in := Input{Kind: KindPlugin, Name: "x", Config: Config{PluginSHA: up.SHA256}, Spec: string(spec), Env: map[string]string{"token": "t0k3n"}}
	_, err := s.Create(context.Background(), "o2", "admin", in)
	var ve *identity.ValidationError
	if !errors.As(err, &ve) || ve.Field != "plugin_sha" {
		t.Fatalf("orbit B used A's module: %v", err)
	}
	// Once B uploads the same file itself, it may use it.
	if _, err := s.UploadPlugin(context.Background(), "o2", "admin", bytes.NewReader(sample(t, "texttools")), nil); err != nil {
		t.Fatal(err)
	}
	c, err := s.Create(context.Background(), "o2", "admin", in)
	if err != nil {
		t.Fatal(err)
	}
	// Update cannot switch to a module the orbit never uploaded.
	other := upload(t, s, sample(t, "httpget"), []byte(`{"name":"h","tools":[{"name":"t"}]}`)) // o1 only
	if _, err := s.Update(context.Background(), "o2", "admin", c.ID, Input{Name: "x", Config: Config{PluginSHA: other.SHA256}}); err == nil {
		t.Fatal("update switched to a foreign module")
	}
}

func TestSweepPlugins(t *testing.T) {
	s := setupPlugins(t, false)
	ctx := context.Background()
	used := upload(t, s, sample(t, "texttools"), nil)
	createPlugin(t, s, used, map[string]string{"token": "t0k3n"})
	idle := upload(t, s, sample(t, "httpget"), []byte(`{"name":"h","tools":[{"name":"t"}]}`))
	old := time.Now().Add(-48 * time.Hour)
	for _, sha := range []string{used.SHA256, idle.SHA256} {
		os.Chtimes(s.pluginPath(sha), old, old)
	}
	// Fresh uploads are kept.
	if n, err := s.SweepPlugins(ctx); err != nil || n != 0 {
		t.Fatalf("fresh sweep: %d %v", n, err)
	}
	// A day later the unused one goes, the connected one stays.
	s.now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	if n, err := s.SweepPlugins(ctx); err != nil || n != 1 {
		t.Fatalf("sweep: %d %v", n, err)
	}
	if _, err := os.Stat(s.pluginPath(idle.SHA256)); !os.IsNotExist(err) {
		t.Fatal("unused module kept")
	}
	if _, err := os.Stat(s.pluginPath(used.SHA256)); err != nil {
		t.Fatal("connected module removed")
	}
	var n int
	s.db.R.QueryRow(`SELECT COUNT(*) FROM plugin_uploads`).Scan(&n)
	if n != 1 {
		t.Fatalf("upload records left: %d", n)
	}
}

// Deleting the only connector of a module keeps the file while the orbit's
// upload record lasts, so connecting it again works without a new upload.
func TestPluginReconnectAfterDelete(t *testing.T) {
	s := setupPlugins(t, false)
	ctx := context.Background()
	up := upload(t, s, sample(t, "texttools"), nil)
	c := createPlugin(t, s, up, map[string]string{"token": "t0k3n"})
	if err := s.Delete(ctx, "o1", "admin", c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.pluginPath(up.SHA256)); err != nil {
		t.Fatalf("file removed while the upload record lasts: %v", err)
	}
	again := createPlugin(t, s, up, map[string]string{"token": "t0k3n"})
	if out := tryTool(t, s, again.ID, "word_count", `{"text":"one two three"}`); out.IsError {
		t.Fatalf("reconnected plugin failed: %+v", out)
	}
}
