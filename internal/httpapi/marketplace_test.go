package httpapi

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mercury/internal/blueprint"
	"mercury/internal/connector"
	"mercury/internal/egress"
	"mercury/internal/flow"
	"mercury/internal/marketplace"
	"mercury/internal/secrets"
	"mercury/internal/testenv"
)

const specDoc = `{"openapi":"3.0.0","info":{"title":"Pets","version":"1"},"servers":[{"url":"http://pets.invalid"}],
"paths":{"/pets":{"get":{"operationId":"listPets","summary":"List pets","responses":{"200":{"description":"ok"}}}}}}`

// marketEnv is an environment with plugins on and a marketplace that reads
// one extra index served by remote (nil for none).
type marketEnv struct {
	*env
	ann, orbit string
	remote     *httptest.Server
	index      atomic.Value // string
	now        atomic.Int64
	files      map[string][]byte
}

func newMarketEnv(t *testing.T, tamper bool) *marketEnv {
	t.Helper()
	testenv.SkipWasmUnderRace(t)
	me := &marketEnv{files: map[string][]byte{}}
	me.now.Store(time.Now().UnixMilli())
	texttools, err := os.ReadFile(filepath.Join("..", "..", "plugins", "examples", "texttools", "texttools.wasm"))
	if err != nil {
		t.Skip("sample plugin is not built")
	}
	me.files["/tt.wasm"] = texttools
	me.files["/spec.json"] = []byte(specDoc)
	sum := sha256.Sum256(texttools)
	tsha := hex.EncodeToString(sum[:])
	if tamper {
		tsha = strings.Repeat("0", 64)
	}
	me.index.Store(`{"version":1,"name":"Acme market","entries":[
	 {"id":"acme-text","kind":"plugin","name":"Acme text","description":"d","author":"Acme","version":"1.0.0","tags":["text"],
	  "source":{"url":"tt.wasm","sha256":"` + tsha + `"}},
	 {"id":"acme-pets","kind":"openapi","name":"Pets API","description":"d","author":"Acme","version":"1.0.0","tags":["api"],
	  "source":{"spec_url":"spec.json","auth":"bearer"}},
	 {"id":"acme-pack","kind":"bundle","name":"Pack","description":"d","author":"Acme","version":"1.0.0","source":{"items":["support-kb","acme-text"]}},
	 {"id":"acme-open","kind":"openapi","name":"Open pets","description":"d","author":"Acme","version":"1.0.0","tags":["api"],
	  "source":{"spec_url":"spec.json"}}
	]}`)
	me.remote = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index.json" {
			io.WriteString(w, me.index.Load().(string))
			return
		}
		if b, ok := me.files[r.URL.Path]; ok {
			w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(me.remote.Close)
	dir := t.TempDir()
	var kr *secrets.Keyring
	me.env = newEnv(t, func(d *Deps) {
		key := make([]byte, 32)
		rand.Read(key)
		kr, _ = secrets.NewKeyring(key)
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		local := egress.NewClient(egress.Options{AllowPrivate: true})
		d.Flows = flow.New(d.DB, d.Identity, nil, flow.Options{Log: log})
		d.Connectors = connector.New(d.DB, kr, d.Identity, local, connector.Options{Log: log, Public: local, Plugins: connector.PluginOptions{Dir: dir}})
		t.Cleanup(d.Connectors.Close)
		d.Market = marketplace.New(marketplace.Options{DB: d.DB, Connectors: d.Connectors, Client: me.remote.Client(),
			Indexes: []string{me.remote.URL + "/index.json"}, Templates: builtins, ValidateTemplate: validateTemplate,
			OrbitTemplates: blueprint.NewCatalog(d.DB).List, Log: log,
			Now: func() time.Time { return time.UnixMilli(me.now.Load()) }})
	})
	me.ann, me.orbit = me.signUp(t, "ann@example.com")
	// The test's connector service has its own keyring: give the orbit a key it can open.
	dek, _ := kr.NewWrappedDEK()
	if _, err := me.db.W.Exec(`UPDATE secrets_keys SET wrapped_dek = ?`, dek); err != nil {
		t.Fatal(err)
	}
	return me
}

func (me *marketEnv) list(t *testing.T, tok, query string) map[string]any {
	t.Helper()
	resp, b := me.do(t, "GET", me.orbit+"/marketplace"+query, tok, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("list %s: %d %v", query, resp.StatusCode, b)
	}
	return b
}

func ids(b map[string]any) []string {
	var out []string
	for _, x := range b["data"].([]any) {
		out = append(out, x.(map[string]any)["id"].(string))
	}
	return out
}

func has(list []string, id string) bool {
	for _, x := range list {
		if x == id {
			return true
		}
	}
	return false
}

func (me *marketEnv) entry(t *testing.T, tok, id string) map[string]any {
	t.Helper()
	resp, b := me.do(t, "GET", me.orbit+"/marketplace/"+id, tok, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("entry %s: %d %v", id, resp.StatusCode, b)
	}
	return b["entry"].(map[string]any)
}

func TestMarketplaceCatalogSearch(t *testing.T) {
	me := newMarketEnv(t, false)
	viewer := me.member(t, me.ann, me.orbit, "vi@example.com", "viewer")

	all := me.list(t, viewer, "") // every member sees the catalog
	got := ids(all)
	for _, id := range []string{"support-starter", "support-kb", "acme-text", "acme-pets"} {
		if !has(got, id) {
			t.Errorf("catalog lacks %s: %v", id, got)
		}
	}
	if all["plugins_enabled"] != true {
		t.Error("plugins should be enabled")
	}
	srcs := all["sources"].([]any)
	if len(srcs) != 2 || srcs[1].(map[string]any)["name"] != "Acme market" || srcs[1].(map[string]any)["count"].(float64) != 4 {
		t.Errorf("sources: %v", srcs)
	}
	if plugins := ids(me.list(t, viewer, "?kind=plugin")); len(plugins) != 1 {
		t.Errorf("plugins: %v", plugins)
	}
	if tpl := ids(me.list(t, viewer, "?kind=template")); len(tpl) != 12 {
		t.Errorf("templates: %v", tpl)
	}
	if r := ids(me.list(t, viewer, "?q=acme&kind=plugins")); len(r) != 4 || has(r, "support-kb") {
		t.Errorf("search + kinds: %v", r)
	}
	if r := ids(me.list(t, viewer, "?tag=api")); len(r) != 2 {
		t.Errorf("tag filter: %v", r)
	}
	if r := ids(me.list(t, viewer, "?q=поддержка&kind=template")); !has(r, "support-kb") {
		t.Errorf("Russian search: %v", r)
	}
	if r := ids(me.list(t, viewer, "?q=zzzz-nothing")); len(r) != 0 {
		t.Errorf("no match: %v", r)
	}
	d := me.entry(t, viewer, "acme-pets")
	if d["author"] != "Acme" || d["origin"] != "remote" || d["installed"] != nil {
		t.Errorf("entry: %v", d)
	}
	if resp, _ := me.do(t, "GET", me.orbit+"/marketplace/nope", viewer, nil); resp.StatusCode != 404 {
		t.Errorf("unknown entry: %d", resp.StatusCode)
	}
	if resp, _ := me.do(t, "GET", me.orbit+"/marketplace", "", nil); resp.StatusCode != 401 {
		t.Errorf("anonymous: %d", resp.StatusCode)
	}
	// An outsider is not a member of this orbit.
	bob, _ := me.signUp(t, "bob@example.com")
	if resp, _ := me.do(t, "GET", me.orbit+"/marketplace", bob, nil); resp.StatusCode/100 != 4 {
		t.Errorf("outsider: %d", resp.StatusCode)
	}
}

func TestMarketplaceInstallPluginAndUpdate(t *testing.T) {
	me := newMarketEnv(t, false)
	editor := me.member(t, me.ann, me.orbit, "ed@example.com", "editor")
	viewer := me.member(t, me.ann, me.orbit, "vi@example.com", "viewer")
	install := func(tok, id string, body any) (*http.Response, map[string]any) {
		return me.do(t, "POST", me.orbit+"/marketplace/"+id+"/install", tok, body)
	}

	if resp, _ := install(viewer, "acme-text", map[string]any{}); resp.StatusCode != 403 {
		t.Fatalf("viewer: %d", resp.StatusCode)
	}
	if resp, _ := install("", "acme-text", map[string]any{}); resp.StatusCode != 401 {
		t.Fatalf("anonymous: %d", resp.StatusCode)
	}
	// Connectors are for admins: an editor may not add one.
	if resp, b := install(editor, "acme-text", map[string]any{}); resp.StatusCode != 403 {
		t.Fatalf("editor: %d %v", resp.StatusCode, b)
	}
	if resp, _ := install(me.ann, "no-such-entry", map[string]any{}); resp.StatusCode != 404 {
		t.Fatalf("unknown: %d", resp.StatusCode)
	}

	// A plugin from an index: downloaded, checked, installed.
	resp, b := install(me.ann, "acme-text", map[string]any{"lang": "en"})
	if resp.StatusCode != 201 || b["status"] != "installed" {
		t.Fatalf("install plugin: %d %v", resp.StatusCode, b)
	}
	c := b["connector"].(map[string]any)
	if c["kind"] != "plugin" || c["name"] != "Acme text" || len(c["tools"].([]any)) == 0 {
		t.Fatalf("connector: %v", c)
	}
	if _, resp2 := me.do(t, "GET", me.orbit+"/connectors/"+c["id"].(string), me.ann, nil); resp2["name"] != "Acme text" {
		t.Fatalf("connector not stored: %v", resp2)
	}
	if in := me.entry(t, editor, "acme-text")["installed"].(map[string]any); in["version"] != "1.0.0" || in["ref_id"] != c["id"] || in["update_available"] != false {
		t.Fatalf("installed state: %v", in)
	}
	if resp, b := install(me.ann, "acme-text", map[string]any{}); resp.StatusCode != 409 {
		t.Fatalf("a second install: %d %v", resp.StatusCode, b)
	}

	// Deleting the connector makes the entry installable again.
	if resp, _ := me.do(t, "DELETE", me.orbit+"/connectors/"+c["id"].(string), me.ann, nil); resp.StatusCode != 204 {
		t.Fatalf("delete connector: %d", resp.StatusCode)
	}
	if me.entry(t, me.ann, "acme-text")["installed"] != nil {
		t.Fatal("a deleted connector still counts as installed")
	}

	// A remote plugin: downloaded, checked, installed; then a newer version.
	resp, b = install(me.ann, "acme-text", map[string]any{})
	if resp.StatusCode != 201 {
		t.Fatalf("install remote plugin: %d %v", resp.StatusCode, b)
	}
	cid := b["connector"].(map[string]any)["id"].(string)
	me.index.Store(strings.Replace(me.index.Load().(string), `"version":"1.0.0","tags":["text"]`, `"version":"1.1.0","tags":["text"]`, 1))
	me.now.Add(int64(2 * time.Hour / time.Millisecond)) // the cached index expires
	e := me.entry(t, me.ann, "acme-text")
	if in := e["installed"].(map[string]any); e["version"] != "1.1.0" || in["version"] != "1.0.0" || in["update_available"] != true {
		t.Fatalf("update not offered: %v", e)
	}
	resp, b = install(me.ann, "acme-text", map[string]any{"update": true})
	if resp.StatusCode != 200 || b["status"] != "updated" || b["connector"].(map[string]any)["id"] != cid {
		t.Fatalf("update: %d %v", resp.StatusCode, b)
	}
	if in := me.entry(t, me.ann, "acme-text")["installed"].(map[string]any); in["version"] != "1.1.0" || in["update_available"] != false {
		t.Fatalf("after update: %v", in)
	}
	if n := me.connectors(t); n != 1 {
		t.Fatalf("an update must not add a connector: %d", n)
	}
	// The install is in the audit log.
	_, au := me.do(t, "GET", me.orbit+"/audit", me.ann, nil)
	if !strings.Contains(toJSON(au), "marketplace.install") {
		t.Errorf("no audit entry: %v", au)
	}
}

func toJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestMarketplaceChecksumMismatchInstallsNothing(t *testing.T) {
	me := newMarketEnv(t, true)
	resp, b := me.do(t, "POST", me.orbit+"/marketplace/acme-text/install", me.ann, map[string]any{})
	if resp.StatusCode != 422 || errBody(b)["code"] != "checksum_mismatch" {
		t.Fatalf("tampered plugin: %d %v", resp.StatusCode, b)
	}
	if n := me.connectors(t); n != 0 {
		t.Fatalf("a connector was created: %d", n)
	}
	var uploads int
	me.db.R.QueryRow(`SELECT COUNT(*) FROM plugin_uploads`).Scan(&uploads)
	if uploads != 0 {
		t.Fatal("the tampered file was stored")
	}
	if me.entry(t, me.ann, "acme-text")["installed"] != nil {
		t.Fatal("recorded as installed")
	}
}

func TestMarketplaceOpenAPIDraftNeedsSecret(t *testing.T) {
	me := newMarketEnv(t, false)
	_, det := me.do(t, "GET", me.orbit+"/marketplace/acme-pets", me.ann, nil)
	draft := det["draft"].(map[string]any)
	fields := draft["fields"].([]any)
	if draft["kind"] != "openapi" || len(fields) != 1 || fields[0].(map[string]any)["kind"] != "secret" {
		t.Fatalf("draft: %v", draft)
	}
	if strings.Contains(toJSON(draft), "secret_hint") {
		t.Fatal("a draft carries no secrets")
	}
	resp, b := me.do(t, "POST", me.orbit+"/marketplace/acme-pets/install", me.ann, map[string]any{})
	if resp.StatusCode != 422 || errBody(b)["code"] != "input_required" || len(errBody(b)["fields"].([]any)) != 1 {
		t.Fatalf("without a key: %d %v", resp.StatusCode, b)
	}
	if n := me.connectors(t); n != 0 {
		t.Fatalf("connectors: %d", n)
	}
	resp, b = me.do(t, "POST", me.orbit+"/marketplace/acme-pets/install", me.ann, map[string]any{"secret": "pet-key-12345678"})
	if resp.StatusCode != 201 {
		t.Fatalf("with a key: %d %v", resp.StatusCode, b)
	}
	c := b["connector"].(map[string]any)
	if c["kind"] != "openapi" || c["has_secret"] != true || strings.Contains(toJSON(b), "pet-key-12345678") {
		t.Fatalf("connector: %v", c)
	}
	// An API without a key installs at once.
	if resp, b := me.do(t, "POST", me.orbit+"/marketplace/acme-open/install", me.ann, map[string]any{}); resp.StatusCode != 201 {
		t.Fatalf("open API: %d %v", resp.StatusCode, b)
	}
}

func (me *marketEnv) connectors(t *testing.T) int {
	t.Helper()
	return len(me.installedConnectors(t))
}

// installedConnectors are the orbit's connectors without the always-present built-in set.
func (me *marketEnv) installedConnectors(t *testing.T) []map[string]any {
	_, list := me.do(t, "GET", me.orbit+"/connectors", me.ann, nil)
	var out []map[string]any
	for _, c := range list["data"].([]any) {
		if m := c.(map[string]any); m["kind"] != "builtin" {
			out = append(out, m)
		}
	}
	return out
}

func TestMarketplaceTemplateAndBundle(t *testing.T) {
	me := newMarketEnv(t, false)
	viewer := me.member(t, me.ann, me.orbit, "vi@example.com", "viewer")
	editor := me.member(t, me.ann, me.orbit, "ed@example.com", "editor")

	if resp, _ := me.do(t, "POST", me.orbit+"/marketplace/support-kb/install", viewer, map[string]any{}); resp.StatusCode != 403 {
		t.Fatalf("viewer: %d", resp.StatusCode)
	}
	resp, b := me.do(t, "POST", me.orbit+"/marketplace/support-kb/install", editor, map[string]any{"name": "My support bot", "lang": "en"})
	if resp.StatusCode != 201 {
		t.Fatalf("template install: %d %v", resp.StatusCode, b)
	}
	tpl := b["template"].(map[string]any)
	if tpl["name"] != "My support bot" || tpl["kind"] != "assistant" || tpl["id"] == "" {
		t.Fatalf("template result: %v", tpl)
	}
	in := me.entry(t, editor, "support-kb")["installed"].(map[string]any)
	if in["ref_kind"] != "app" || in["ref_id"] != tpl["id"] {
		t.Fatalf("installed: %v", in)
	}
	// Installing through the template endpoint counts too.
	resp, b = me.do(t, "POST", me.orbit+"/templates/ticket-triage/use", editor, map[string]any{})
	if resp.StatusCode != 201 {
		t.Fatalf("use: %d %v", resp.StatusCode, b)
	}
	if me.entry(t, editor, "ticket-triage")["installed"] == nil {
		t.Fatal("use through /templates is not recorded")
	}

	// The built-in bundle holds templates only; both are there already.
	resp, b = me.do(t, "POST", me.orbit+"/marketplace/support-starter/install", me.ann, map[string]any{})
	if resp.StatusCode != 201 || b["status"] != "installed" || me.entry(t, me.ann, "support-starter")["installed"] == nil {
		t.Fatalf("built-in bundle: %d %v", resp.StatusCode, b)
	}

	// A bundle from an index: the template is already there (skipped), the plugin is new.
	resp, b = me.do(t, "POST", me.orbit+"/marketplace/acme-pack/install", me.ann, map[string]any{})
	if resp.StatusCode != 201 || b["status"] != "installed" {
		t.Fatalf("bundle: %d %v", resp.StatusCode, b)
	}
	items := b["items"].([]any)
	st := map[string]string{}
	for _, it := range items {
		m := it.(map[string]any)
		st[m["id"].(string)] = m["status"].(string)
	}
	if st["support-kb"] != "already" || st["acme-text"] != "installed" {
		t.Fatalf("bundle items: %v", st)
	}
	if me.entry(t, me.ann, "acme-pack")["installed"] == nil {
		t.Fatal("bundle not recorded")
	}
	// An editor cannot install a bundle that holds a plugin: the plugin is reported, not forced.
	me.do(t, "DELETE", me.orbit+"/connectors/"+me.firstConnector(t), me.ann, nil)
	_, b = me.do(t, "POST", me.orbit+"/marketplace/acme-pack/install", editor, map[string]any{})
	st = map[string]string{}
	for _, it := range b["items"].([]any) {
		m := it.(map[string]any)
		st[m["id"].(string)] = m["status"].(string)
	}
	if b["status"] != "partial" || st["acme-text"] != "failed" {
		t.Fatalf("editor bundle: %v", b)
	}
}

func (me *marketEnv) firstConnector(t *testing.T) string {
	return me.installedConnectors(t)[0]["id"].(string)
}

func TestMarketplacePublicationsExportAndRemoteTemplate(t *testing.T) {
	me := newMarketEnv(t, false)
	editor := me.member(t, me.ann, me.orbit, "ed@example.com", "editor")
	other := me.member(t, me.ann, me.orbit, "ed2@example.com", "editor")
	_, o2 := me.do(t, "POST", "/api/v1/orbits", me.ann, map[string]string{"name": "Second"})
	bob, bobOrbit := me.ann, "/api/v1/orbits/"+o2["id"].(string) // another orbit

	_, a := me.do(t, "POST", me.orbit+"/assistants", editor, map[string]string{"name": "Concierge"})
	appID := a["id"].(string)
	resp, b := me.do(t, "POST", me.orbit+"/apps/"+appID+"/template", editor, map[string]any{
		"title": map[string]string{"en": "Concierge", "ru": "Консьерж"}, "tags": []map[string]string{{"en": "hotel", "ru": "отель"}}, "icon": "🛎"})
	if resp.StatusCode != 201 {
		t.Fatalf("publish: %d %v", resp.StatusCode, b)
	}
	tid := b["template"].(map[string]any)["id"].(string)

	// The publication is in the catalog of its orbit, and only there.
	e := me.entry(t, other, tid)
	if e["origin"] != "orbit" || e["kind"] != "template" || e["version"] != "1" || e["icon"] != "🛎" {
		t.Fatalf("publication entry: %v", e)
	}
	if _, bl := me.do(t, "GET", bobOrbit+"/marketplace", bob, nil); has(ids(bl), tid) {
		t.Fatal("another orbit sees the publication")
	}
	// A publication installs like any template.
	resp, b = me.do(t, "POST", me.orbit+"/marketplace/"+tid+"/install", other, map[string]any{})
	if resp.StatusCode != 201 {
		t.Fatalf("install publication: %d %v", resp.StatusCode, b)
	}

	// Export: the author and admins; not another editor, not another orbit.
	exp := me.orbit + "/marketplace/publications/" + tid + "/export"
	if resp, _ := me.do(t, "GET", exp, other, nil); resp.StatusCode != 403 {
		t.Fatalf("non-author editor export: %d", resp.StatusCode)
	}
	if resp, _ := me.do(t, "GET", bobOrbit+"/marketplace/publications/"+tid+"/export", bob, nil); resp.StatusCode != 404 {
		t.Fatalf("other orbit export: %d", resp.StatusCode)
	}
	if resp, _ := me.do(t, "GET", me.orbit+"/marketplace/publications/support-kb/export", me.ann, nil); resp.StatusCode != 404 {
		t.Fatalf("built-in export: %d", resp.StatusCode)
	}
	resp, ex := me.do(t, "GET", exp, editor, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("export: %d %v", resp.StatusCode, ex)
	}
	idxJSON, _ := json.Marshal(ex["index"])
	file := []byte(ex["file"].(string))
	idx, rej, err := marketplace.ParseIndex(idxJSON, nil, false) // relative address, no base: must fail resolve
	if err == nil && len(rej) == 0 && len(idx.Entries) != 0 {
		t.Fatal("a relative address must need a base")
	}
	base := me.remote.URL + "/index.json"
	pb, _ := parseURL(base)
	idx, rej, err = marketplace.ParseIndex(idxJSON, pb, false)
	if err != nil || len(rej) != 0 || len(idx.Entries) != 1 {
		t.Fatalf("exported index: %v %v", err, rej)
	}
	ent := idx.Entries[0]
	sum := sha256.Sum256(file)
	if ent.ID != tid || ent.Source.SHA256 != hex.EncodeToString(sum[:]) || ent.Source.URL != me.remote.URL+"/"+tid+".yaml" || ent.Author != "viewer" && ent.Author == "" {
		t.Fatalf("exported entry: %+v", ent)
	}
	if _, err := blueprint.ParseTemplate(file, "remote"); err != nil {
		t.Fatalf("the exported template does not read back: %v", err)
	}
	for part, ctype := range map[string]string{"index": "application/json", "template": "application/yaml"} {
		req, _ := http.NewRequest("GET", me.srv.URL+exp+"?part="+part, nil)
		req.Header.Set("Authorization", "Bearer "+editor)
		r, err := me.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != 200 || r.Header.Get("Content-Type") != ctype || !strings.Contains(r.Header.Get("Content-Disposition"), "attachment") || len(body) == 0 {
			t.Fatalf("part %s: %d %s", part, r.StatusCode, r.Header.Get("Content-Type"))
		}
	}

	// Another server reads the shared files: put them behind a remote index and use the template.
	me.files["/"+tid+".yaml"] = file
	remoteID := tid
	// The same orbit already has the id as a publication, so serve it from a fresh market that has none.
	m2 := marketplace.New(marketplace.Options{DB: me.db, Client: me.remote.Client(), Indexes: []string{me.remote.URL + "/shared.json"},
		Templates: builtins, ValidateTemplate: validateTemplate})
	me.files["/shared.json"] = idxJSON
	tpl, err := m2.RemoteTemplate(t.Context(), remoteID)
	if err != nil || tpl == nil || tpl.ID != tid || tpl.Source != "remote" {
		t.Fatalf("remote template: %v %v", tpl, err)
	}
	// A file that is not the one the index names is refused.
	me.files["/"+tid+".yaml"] = append(append([]byte{}, file...), "\n# changed\n"...)
	m3 := marketplace.New(marketplace.Options{DB: me.db, Client: me.remote.Client(), Indexes: []string{me.remote.URL + "/shared.json"},
		Templates: builtins, ValidateTemplate: validateTemplate})
	if tpl, err := m3.RemoteTemplate(t.Context(), remoteID); err == nil || tpl != nil {
		t.Fatalf("a changed template file was accepted: %v", err)
	}

	// Deleting the publication removes it from the catalog.
	if resp, _ := me.do(t, "DELETE", me.orbit+"/templates/"+tid, me.ann, nil); resp.StatusCode != 204 {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if has(ids(me.list(t, me.ann, "")), tid) {
		t.Fatal("deleted publication is still listed")
	}
}

func TestMarketplaceRemoteTemplateUsedThroughTemplatesEndpoint(t *testing.T) {
	me := newMarketEnv(t, false)
	// Build a template file from a built-in template, rename it and serve it as a remote entry.
	list, _ := builtins()
	src := list[0]
	file, err := src.File()
	if err != nil {
		t.Fatal(err)
	}
	file = []byte(strings.Replace(string(file), "id: "+src.ID, "id: far-template", 1))
	sum := sha256.Sum256(file)
	me.files["/far.yaml"] = file
	me.index.Store(`{"version":1,"name":"Far","entries":[{"id":"far-template","kind":"template","name":"Far","description":"d","author":"Far","version":"2.0.0",
		"source":{"url":"far.yaml","sha256":"` + hex.EncodeToString(sum[:]) + `"}}]}`)
	resp, b := me.do(t, "POST", me.orbit+"/marketplace/far-template/install", me.ann, map[string]any{})
	if resp.StatusCode != 201 {
		t.Fatalf("install remote template: %d %v", resp.StatusCode, b)
	}
	in := me.entry(t, me.ann, "far-template")["installed"].(map[string]any)
	if in["version"] != "2.0.0" || in["ref_kind"] != "app" {
		t.Fatalf("installed: %v", in)
	}
}

func parseURL(s string) (*url.URL, error) { return url.Parse(s) }
