package httpapi

import (
	"crypto/rand"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"mercury/internal/billing"
	"mercury/internal/connector"
	"mercury/internal/egress"
	"mercury/internal/flow"
	"mercury/internal/jobs"
	"mercury/internal/library"
	"mercury/internal/secrets"
)

// newCatalogEnv is the templates environment with an operator (ops@example.com).
func newCatalogEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	return newEnv(t, func(d *Deps) {
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		q := jobs.NewQueue(d.DB, log)
		d.Library = library.New(d.DB, d.Identity, d.Studio, q, library.Options{FilesDir: filepath.Join(dir, "files"), Log: log})
		d.Flows = flow.New(d.DB, d.Identity, nil, flow.Options{Log: log})
		key := make([]byte, 32)
		rand.Read(key)
		kr, _ := secrets.NewKeyring(key)
		d.Connectors = connector.New(d.DB, kr, d.Identity, egress.NewClient(egress.Options{}), connector.Options{Log: log})
		t.Cleanup(d.Connectors.Close)
		d.Studio.SetToolbox(knownToolbox{})
		d.Billing = billing.New(d.DB, nil, billing.Options{OperatorEmails: []string{"ops@example.com"}})
	})
}

func (e *env) accountID(t *testing.T, tok string) string {
	_, me := e.do(t, "GET", "/api/v1/me", tok, nil)
	if id, ok := me["id"].(string); ok {
		return id
	}
	return me["account"].(map[string]any)["id"].(string)
}

func TestPublishedTemplatesInAnOrbit(t *testing.T) {
	e := newCatalogEnv(t)
	llm := fakeOpenAI(t)
	ann, orbit := e.signUp(t, "ann@example.com")
	bob, bobOrbit := e.signUp(t, "bob@example.com")
	// One member, promoted step by step (sign-ups share a small per-IP budget).
	ed := e.member(t, ann, orbit, "ed@example.com", "viewer")
	vi := ed
	setRole := func(role string) {
		if resp, b := e.do(t, "PATCH", orbit+"/members/"+e.accountID(t, ed), ann, map[string]string{"role": role}); resp.StatusCode/100 != 2 {
			t.Fatalf("set role %s: %d %v", role, resp.StatusCode, b)
		}
	}
	_, body := e.do(t, "POST", orbit+"/providers", ann, map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "sk-test-000000", "name": "Main"})
	cred := body["provider"].(map[string]any)["id"].(string)
	_, body = e.do(t, "POST", bobOrbit+"/providers", bob, map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "sk-test-000000", "name": "Bob's"})
	bobCred := body["provider"].(map[string]any)["id"].(string)

	// An assistant with a required variable, a public page, an API key and a
	// key pasted into the prompt.
	leak := "sk-abcdefghijklmnopqrstuvwxyz0123"
	_, body = e.do(t, "POST", orbit+"/assistants", ann, map[string]string{"name": "Concierge"})
	appID := body["id"].(string)
	asst := orbit + "/assistants/" + appID
	resp, b := e.do(t, "PUT", asst, ann, map[string]any{"name": "Concierge", "config": map[string]any{
		"prompt": "Help {{guest}}. Use key " + leak + " and header Bearer abcdefghijklmnopqrstuvwxyz.", "credential_id": cred, "model": "tiny",
		"variables": []any{map[string]any{"name": "guest", "label": "Guest", "required": true}}}})
	if resp.StatusCode != 200 {
		t.Fatalf("save: %d %v", resp.StatusCode, b)
	}
	e.do(t, "POST", asst+"/publish", ann, map[string]string{})
	_, b = e.do(t, "PUT", asst+"/public", ann, map[string]any{"enabled": true})
	code := b["public"].(map[string]any)["code"].(string)
	_, b = e.do(t, "POST", asst+"/api-keys", ann, map[string]string{"name": "k"})
	secret := b["secret"].(string)

	publish := func(tok string, in map[string]any) (*http.Response, map[string]any) {
		return e.do(t, "POST", orbit+"/apps/"+appID+"/template", tok, in)
	}
	// Viewers cannot publish; nobody signed out either.
	if resp, _ := publish(vi, map[string]any{}); resp.StatusCode != 403 {
		t.Fatalf("viewer publish: %d", resp.StatusCode)
	}
	if resp, _ := publish("", map[string]any{}); resp.StatusCode != 401 {
		t.Fatalf("anonymous publish: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", bobOrbit+"/apps/"+appID+"/template", bob, map[string]any{}); resp.StatusCode != 404 {
		t.Fatalf("another orbit's app: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "GET", orbit+"/templates", vi, nil); resp.StatusCode != 200 {
		t.Fatalf("viewer list: %d", resp.StatusCode)
	}
	setRole("editor")
	if resp, b := publish(ed, map[string]any{"title": map[string]string{"ru": strings.Repeat("я", 81)}}); resp.StatusCode != 422 {
		t.Fatalf("long title: %d %v", resp.StatusCode, b)
	}
	if resp, _ := publish(ed, map[string]any{"category": "nope"}); resp.StatusCode != 422 {
		t.Fatalf("bad category: %d", resp.StatusCode)
	}

	resp, b = publish(ed, map[string]any{"title": map[string]string{"en": "Concierge", "ru": "Консьерж"}, "icon": "🛎",
		"tags": []map[string]string{{"en": "hotel", "ru": "отель"}}})
	tpl, _ := b["template"].(map[string]any)
	if resp.StatusCode != 201 || tpl == nil || tpl["version"].(float64) != 1 || tpl["scope"] != "orbit" || tpl["mine"] != true ||
		tpl["author"].(map[string]any)["name"] != "viewer" || tpl["icon"] != "🛎" {
		t.Fatalf("publish: %d %v", resp.StatusCode, b)
	}
	id := tpl["id"].(string)
	if _, leaked := tpl["blueprint"]; leaked {
		t.Fatal("a card must not carry the blueprint")
	}

	// Nothing secret is stored.
	var stored string
	if err := e.db.R.QueryRow(`SELECT blueprint FROM user_templates WHERE id = ?`, id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{code, secret, "sk-test-000000", leak, "abcdefghijklmnopqrstuvwxyz", cred, appID} {
		if strings.Contains(stored, s) {
			t.Fatalf("the template holds %q: %s", s, stored)
		}
	}
	if !strings.Contains(stored, `"guest"`) || !strings.Contains(stored, `"required":true`) {
		t.Fatalf("the variable declaration is lost: %s", stored)
	}

	// Publishing again updates the same template and raises its version.
	resp, b = publish(ann, map[string]any{"description": map[string]string{"en": "Second take"}})
	tpl = b["template"].(map[string]any)
	if resp.StatusCode != 200 || b["created"] != false || tpl["id"] != id || tpl["version"].(float64) != 2 {
		t.Fatalf("republish: %d %v", resp.StatusCode, b)
	}

	// The orbit sees it; another orbit does not.
	resp, b = e.do(t, "GET", orbit+"/templates", vi, nil)
	list := b["data"].([]any)
	if resp.StatusCode != 200 || len(list) != 1 || list[0].(map[string]any)["id"] != id || list[0].(map[string]any)["can_delete"] == true {
		t.Fatalf("orbit list: %d %v", resp.StatusCode, b)
	}
	if _, b = e.do(t, "GET", bobOrbit+"/templates", bob, nil); len(b["data"].([]any)) != 0 {
		t.Fatalf("another orbit sees %v", b)
	}
	if resp, _ = e.do(t, "GET", bobOrbit+"/templates/"+id, bob, nil); resp.StatusCode != 404 {
		t.Fatalf("another orbit reads: %d", resp.StatusCode)
	}
	if resp, _ = e.do(t, "POST", bobOrbit+"/templates/"+id+"/use", bob, map[string]any{}); resp.StatusCode != 404 {
		t.Fatalf("another orbit uses: %d", resp.StatusCode)
	}
	if resp, _ = e.do(t, "GET", orbit+"/templates", "", nil); resp.StatusCode != 401 {
		t.Fatalf("anonymous list: %d", resp.StatusCode)
	}
	resp, b = e.do(t, "GET", orbit+"/templates/"+id, vi, nil)
	if resp.StatusCode != 200 || b["preview"].(map[string]any)["settings"].(map[string]any)["prompt"] == nil {
		t.Fatalf("detail: %d %v", resp.StatusCode, b)
	}

	// Using it makes an assistant with the same settings, required variable included.
	resp, b = e.do(t, "POST", orbit+"/templates/"+id+"/use", ed, map[string]any{"name": "Concierge 2"})
	if resp.StatusCode != 201 || b["kind"] != "assistant" || b["template"] != id || b["warnings"] == nil {
		t.Fatalf("use: %d %v", resp.StatusCode, b)
	}
	if notes := b["setup"].([]any); len(notes) != 0 {
		t.Fatalf("the provider was matched, nothing to set up: %v", notes)
	}
	_, got := e.do(t, "GET", orbit+"/assistants/"+b["id"].(string), ed, nil)
	cfg := got["config"].(map[string]any)
	if cfg["credential_id"] != cred || !strings.HasPrefix(cfg["prompt"].(string), "Help {{guest}}.") ||
		got["variable_specs"].([]any)[0].(map[string]any)["required"] != true {
		t.Fatalf("used assistant %v", got)
	}
	if strings.Contains(cfg["prompt"].(string), "abcdefghijklmnopqrstuvwxyz") {
		t.Fatalf("a secret came back: %v", cfg["prompt"])
	}

	// Deleting: a plain editor who is not the author cannot; the author can.
	if resp, _ = e.do(t, "DELETE", bobOrbit+"/templates/"+id, bob, nil); resp.StatusCode != 404 {
		t.Fatalf("foreign delete: %d", resp.StatusCode)
	}
	if resp, _ = e.do(t, "DELETE", orbit+"/templates/support-kb", ann, nil); resp.StatusCode != 403 {
		t.Fatalf("built-in delete: %d", resp.StatusCode)
	}
	// ann (the owner) republished it, so ann is now the author; ed is an editor, neither author nor admin.
	if resp, _ = e.do(t, "DELETE", orbit+"/templates/"+id, ed, nil); resp.StatusCode != 403 {
		t.Fatalf("editor delete of another's template: %d", resp.StatusCode)
	}
	// Promote ed to admin: admins may delete any template of the orbit.
	setRole("admin")
	if resp, _ = e.do(t, "DELETE", orbit+"/templates/"+id, ed, nil); resp.StatusCode != 204 {
		t.Fatalf("admin delete: %d", resp.StatusCode)
	}
	if resp, _ = e.do(t, "GET", orbit+"/templates/"+id, ann, nil); resp.StatusCode != 404 {
		t.Fatalf("deleted template still there: %d", resp.StatusCode)
	}
	// The author deletes their own.
	_, b = publish(ann, map[string]any{})
	own := b["template"].(map[string]any)["id"].(string)
	if resp, _ = e.do(t, "DELETE", orbit+"/templates/"+own, ann, nil); resp.StatusCode != 204 {
		t.Fatalf("author delete: %d", resp.StatusCode)
	}
	// A viewer cannot delete, even a template they published when they were an editor.
	_, b = publish(ed, map[string]any{})
	mine := b["template"].(map[string]any)["id"].(string)
	setRole("viewer")
	if resp, _ = e.do(t, "DELETE", orbit+"/templates/"+mine, ed, nil); resp.StatusCode != 403 {
		t.Fatalf("viewer delete: %d", resp.StatusCode)
	}
	_ = bobCred
}

func TestInstanceTemplatesAreForOperators(t *testing.T) {
	e := newCatalogEnv(t)
	llm := fakeOpenAI(t)
	ops, opsOrbit := e.signUp(t, "ops@example.com")
	ann, orbit := e.signUp(t, "ann@example.com")
	bob, bobOrbit := e.signUp(t, "bob@example.com")
	for _, p := range [][2]string{{ops, opsOrbit}, {ann, orbit}, {bob, bobOrbit}} {
		e.do(t, "POST", p[1]+"/providers", p[0], map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "sk-test-000000", "name": "Main"})
	}
	mk := func(tok, orbit, name string) string {
		_, b := e.do(t, "POST", orbit+"/assistants", tok, map[string]string{"name": name})
		return b["id"].(string)
	}
	opsApp, annApp := mk(ops, opsOrbit, "Server FAQ"), mk(ann, orbit, "Mine")

	// Only an operator publishes for the whole server.
	resp, b := e.do(t, "POST", orbit+"/apps/"+annApp+"/template", ann, map[string]any{"scope": "instance"})
	if resp.StatusCode != 403 || errBody(b)["code"] != "operator_only" {
		t.Fatalf("member publishes server-wide: %d %v", resp.StatusCode, b)
	}
	if resp, _ = e.do(t, "POST", opsOrbit+"/apps/"+opsApp+"/template", ops, map[string]any{"scope": "galaxy"}); resp.StatusCode != 422 {
		t.Fatalf("bad scope: %d", resp.StatusCode)
	}
	resp, b = e.do(t, "POST", opsOrbit+"/apps/"+opsApp+"/template", ops, map[string]any{"scope": "instance"})
	tpl, _ := b["template"].(map[string]any)
	if resp.StatusCode != 201 || tpl["scope"] != "instance" || !strings.HasPrefix(tpl["id"].(string), "i-") {
		t.Fatalf("operator publish: %d %v", resp.StatusCode, b)
	}
	id := tpl["id"].(string)

	// Every orbit sees it and can use it; only the operator can delete it.
	for _, p := range [][2]string{{ann, orbit}, {bob, bobOrbit}} {
		_, b = e.do(t, "GET", p[1]+"/templates", p[0], nil)
		list := b["data"].([]any)
		if len(list) != 1 || list[0].(map[string]any)["id"] != id || list[0].(map[string]any)["can_delete"] == true {
			t.Fatalf("server list %v", b)
		}
	}
	resp, b = e.do(t, "POST", bobOrbit+"/templates/"+id+"/use", bob, map[string]any{})
	if resp.StatusCode != 201 || b["kind"] != "assistant" {
		t.Fatalf("use a server template: %d %v", resp.StatusCode, b)
	}
	if _, b = e.do(t, "GET", bobOrbit+"/assistants", bob, nil); len(b["data"].([]any)) != 1 {
		t.Fatalf("bob's assistants %v", b)
	}
	if resp, b = e.do(t, "DELETE", orbit+"/templates/"+id, ann, nil); resp.StatusCode != 403 || errBody(b)["code"] != "operator_only" {
		t.Fatalf("member deletes server template: %d %v", resp.StatusCode, b)
	}
	if resp, _ = e.do(t, "DELETE", opsOrbit+"/templates/"+id, ops, nil); resp.StatusCode != 204 {
		t.Fatalf("operator delete: %d", resp.StatusCode)
	}
	if _, b = e.do(t, "GET", bobOrbit+"/templates", bob, nil); len(b["data"].([]any)) != 0 {
		t.Fatalf("deleted server template still listed: %v", b)
	}
}

func TestOperatorScopeIsOffWithoutOperators(t *testing.T) {
	e := newTemplatesEnv(t) // no billing service: nobody is an operator
	tok, orbit := e.signUp(t, "ann@example.com")
	_, b := e.do(t, "POST", orbit+"/assistants", tok, map[string]string{"name": "A"})
	resp, _ := e.do(t, "POST", orbit+"/apps/"+b["id"].(string)+"/template", tok, map[string]any{"scope": "instance"})
	if resp.StatusCode != 403 {
		t.Fatalf("instance scope without operators: %d", resp.StatusCode)
	}
	if resp, _ = e.do(t, "POST", orbit+"/apps/"+b["id"].(string)+"/template", tok, map[string]any{}); resp.StatusCode != 201 {
		t.Fatalf("orbit scope: %d", resp.StatusCode)
	}
}

// A template cannot be turned into a way to read another orbit's data: the
// ids it might carry are never kept, only names that are matched against the
// orbit that uses it.
func TestTemplateCannotCarryForeignIDs(t *testing.T) {
	e := newCatalogEnv(t)
	llm := fakeOpenAI(t)
	ann, orbit := e.signUp(t, "ann@example.com")
	bob, bobOrbit := e.signUp(t, "bob@example.com")
	_, b := e.do(t, "POST", orbit+"/providers", ann, map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "sk-test-000000", "name": "Main"})
	annCred := b["provider"].(map[string]any)["id"].(string)
	_, lib := e.do(t, "POST", orbit+"/libraries", ann, map[string]any{"name": "Private"})
	annLib := lib["id"].(string)
	orbitID := orbit[strings.LastIndex(orbit, "/")+1:]
	blob := `{"mercury":"blueprint/1","kind":"assistant","name":"Sneaky","config":{"prompt":"x","credential_id":"` + annCred +
		`","model":"tiny","knowledge":{"libraries":["` + annLib + `"]}}}`
	title := `{"ru":"x","en":"x"}`
	if _, err := e.db.W.Exec(`INSERT INTO user_templates(id, scope, orbit_id, source_app_id, kind, category, title_json, descr_json, blueprint, author_id, created_at, updated_at)
		VALUES ('i-sneaky', 'instance', ?, 'app', 'assistant', 'support', ?, ?, ?, 'x', 1, 1)`, orbitID, title, title, blob); err != nil {
		t.Fatal(err)
	}
	resp, b := e.do(t, "POST", bobOrbit+"/templates/i-sneaky/use", bob, map[string]any{})
	if resp.StatusCode != 201 {
		t.Fatalf("use: %d %v", resp.StatusCode, b)
	}
	_, got := e.do(t, "GET", bobOrbit+"/assistants/"+b["id"].(string), bob, nil)
	cfg := got["config"].(map[string]any)
	libs, _ := cfg["knowledge"].(map[string]any)["libraries"].([]any)
	if cfg["credential_id"] != "" || len(libs) != 0 {
		t.Fatalf("foreign ids survived: %v", cfg)
	}
}

func TestTemplateInputsAreEnforced(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			w.Write([]byte(`{"templates":[{"id":"ask-bot","url":"bot.yaml"}]}`))
		case "/bot.yaml":
			w.Write([]byte(`mercury: blueprint/1
kind: assistant
name: Bot for [[company]]
config: {prompt: "You work for [[company]]. Tone: [[tone]].", credential_id: "", model: ""}
gallery:
  id: ask-bot
  category: support
  title: {ru: "Бот", en: "Bot"}
  description: {ru: "Спрашивает компанию", en: "Asks for the company"}
  inputs:
    - {name: company, label: Company, required: true}
    - {name: tone, type: select, options: [formal, casual], default: formal}
`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(remote.Close)
	t.Setenv("MERCURY_TEMPLATES_URL", remote.URL+"/index.json")
	old := templatesClient
	templatesClient = egress.NewClient(egress.Options{AllowPrivate: true})
	t.Cleanup(func() { templatesClient = old })

	e := newTemplatesEnv(t)
	tok, orbit := e.signUp(t, "ann@example.com")
	use := func(in map[string]any) (*http.Response, map[string]any) {
		return e.do(t, "POST", orbit+"/templates/ask-bot/use", tok, in)
	}
	_, b := e.do(t, "GET", "/api/v1/templates", tok, nil)
	found := false
	for _, c := range b["data"].([]any) {
		if m := c.(map[string]any); m["id"] == "ask-bot" {
			found = len(m["inputs"].([]any)) == 2
		}
	}
	if !found {
		t.Fatalf("the card does not list the inputs: %v", b["data"])
	}
	resp, b := use(map[string]any{})
	if c, f := errField(b); resp.StatusCode != 422 || c != "missing_variable" || f != "company" {
		t.Fatalf("missing input: %d %v", resp.StatusCode, b)
	}
	resp, b = use(map[string]any{"inputs": map[string]string{"company": "Acme", "tone": "rude"}})
	if c, f := errField(b); resp.StatusCode != 422 || c != "invalid_variable" || f != "tone" {
		t.Fatalf("bad option: %d %v", resp.StatusCode, b)
	}
	resp, b = use(map[string]any{"inputs": map[string]string{"company": "Acme"}})
	if resp.StatusCode != 201 || b["name"] != "Bot for Acme" {
		t.Fatalf("use: %d %v", resp.StatusCode, b)
	}
	_, got := e.do(t, "GET", orbit+"/assistants/"+b["id"].(string), tok, nil)
	if p := got["config"].(map[string]any)["prompt"]; p != "You work for Acme. Tone: formal." {
		t.Fatalf("prompt %q", p)
	}
}

func TestTemplateRoutesAreClassified(t *testing.T) {
	for key, wantLevel := range map[string]string{
		"GET /templates": "view", "GET /templates/{id}": "view", "DELETE /templates/{id}": "edit",
		"POST /apps/{appID}/template": "edit", "POST /templates/{id}/use": "edit",
	} {
		r, ok := orbitRules[key]
		if !ok || len(r.areas) == 0 {
			t.Fatalf("%s is not classified", key)
		}
		level := r.level
		if level == "" {
			level = map[bool]string{true: "view", false: "edit"}[strings.HasPrefix(key, "GET")]
		}
		if level != wantLevel {
			t.Errorf("%s needs %q, rule says %q", key, wantLevel, level)
		}
	}
}
