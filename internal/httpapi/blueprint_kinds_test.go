package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"mercury/internal/blob"
	"mercury/internal/blueprint"
	"mercury/internal/flow"
	"mercury/internal/jobs"
	"mercury/internal/library"
)

// Every path that copies an assistant must keep what kind it is and the
// settings only that kind has: a text generator's form, prompt template and
// main variable; an agent's profile, strategy, skills and step budget. An
// agent's files stay behind, and each path says so.

// kindsEnv is the templates environment with storage for agents' files.
func kindsEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	return newEnv(t, func(d *Deps) {
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		q := jobs.NewQueue(d.DB, log)
		d.Library = library.New(d.DB, d.Identity, d.Studio, q, library.Options{FilesDir: filepath.Join(dir, "files"), Log: log})
		d.Flows = flow.New(d.DB, d.Identity, nil, flow.Options{Log: log})
		d.Studio.SetBlobs(blob.NewFS(filepath.Join(dir, "blobs")))
		d.Studio.SetToolbox(knownToolbox{})
	})
}

// getRaw reads a response body as text.
func (e *env) getRaw(t *testing.T, path, token string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest("GET", e.srv.URL+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

// kindApp is an app made for a kind, with the kind's settings filled in.
type kindApp struct {
	id   string
	kind string
}

// snapshot is what a copy must keep, read from the API and independent of ids.
func snapshot(t *testing.T, e *env, tok, orbit, id string) map[string]any {
	t.Helper()
	_, a := e.do(t, "GET", orbit+"/assistants/"+id, tok, nil)
	cfg := a["config"].(map[string]any)
	out := map[string]any{"name": a["name"], "kind": cfg["kind"], "prompt": cfg["prompt"], "profile": cfg["profile"],
		"variables": cfg["variables"], "completion": cfg["completion"], "model": cfg["model"]}
	ag, _ := cfg["agent"].(map[string]any)
	out["strategy"], out["max_steps"] = ag["strategy"], ag["max_steps"]
	// Skills compared by name: their ids differ between orbits.
	var names []string
	if ids, ok := ag["skills"].([]any); ok && len(ids) > 0 {
		_, sk := e.do(t, "GET", orbit+"/skills", tok, nil)
		for _, want := range ids {
			for _, s := range sk["data"].([]any) {
				if s.(map[string]any)["id"] == want {
					names = append(names, s.(map[string]any)["name"].(string))
				}
			}
		}
	}
	out["skills"] = names
	if cfg["kind"] == "agent" {
		_, f := e.do(t, "GET", orbit+"/assistants/"+id+"/files", tok, nil)
		var fn []string
		for _, x := range f["data"].([]any) {
			fn = append(fn, x.(map[string]any)["name"].(string))
		}
		out["files"] = fn
	}
	return out
}

// makeKinds creates one text generator and one agent with every kind-specific setting.
func makeKinds(t *testing.T, e *env, tok, orbit, cred string, files bool) map[string]kindApp {
	t.Helper()
	// A skill and a file for the agent.
	resp, b := e.upload(t, orbit+"/skills/upload", tok, "SKILL.md", []byte(apiSkill))
	if resp.StatusCode != 201 {
		t.Fatalf("skill: %d %v", resp.StatusCode, b)
	}
	skillID := b["skill"].(map[string]any)["id"].(string)

	resp, b = e.do(t, "POST", orbit+"/text-generators", tok, map[string]string{"name": "Slogans", "description": "Short slogans", "icon": "✍"})
	if resp.StatusCode != 201 {
		t.Fatalf("text generator: %d %v", resp.StatusCode, b)
	}
	tg := b["id"].(string)
	resp, b = e.do(t, "PUT", orbit+"/assistants/"+tg, tok, map[string]any{"name": "Slogans", "config": map[string]any{
		"prompt": "Write a slogan for {{product}} in a {{tone}} tone.", "credential_id": cred, "model": "tiny",
		"variables": []map[string]any{
			{"name": "product", "label": "Product", "required": true},
			{"name": "tone", "type": "select", "options": []string{"fun", "serious"}, "default": "fun"},
		},
		"completion": map[string]any{"main_variable": "product"},
	}})
	if resp.StatusCode != 200 {
		t.Fatalf("text generator update: %d %v", resp.StatusCode, b)
	}

	resp, b = e.do(t, "POST", orbit+"/agents", tok, map[string]string{"name": "Scout", "role": "Researcher", "description": "Finds facts", "icon": "🔎"})
	if resp.StatusCode != 201 {
		t.Fatalf("agent: %d %v", resp.StatusCode, b)
	}
	ag := b["id"].(string)
	resp, b = e.do(t, "PUT", orbit+"/assistants/"+ag, tok, map[string]any{"name": "Scout", "config": map[string]any{
		"prompt": "You research {{topic}}.", "credential_id": cred, "model": "tiny",
		"agent": map[string]any{"strategy": "react", "max_steps": 4, "skills": []string{skillID}},
	}})
	if resp.StatusCode != 200 {
		t.Fatalf("agent update: %d %v", resp.StatusCode, b)
	}
	if files {
		if resp, b = e.upload(t, orbit+"/assistants/"+ag+"/files", tok, "notes.md", []byte("# Price list\nCoffee costs 3.")); resp.StatusCode != 201 {
			t.Fatalf("file: %d %v", resp.StatusCode, b)
		}
	}
	return map[string]kindApp{"completion": {tg, "completion"}, "agent": {ag, "agent"}}
}

// withoutFiles is what a copy made across a blueprint may differ in: the agent's files stay behind.
func withoutFiles(s map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range s {
		if k != "files" {
			out[k] = v
		}
	}
	return out
}

func sameKindSettings(t *testing.T, path string, got, want map[string]any, files bool) {
	t.Helper()
	if !files {
		got, want = withoutFiles(got), withoutFiles(want)
	}
	// Names differ by design (a copy, a template use); the settings must not.
	g, w := map[string]any{}, map[string]any{}
	for k, v := range got {
		if k != "name" {
			g[k] = v
		}
	}
	for k, v := range want {
		if k != "name" {
			w[k] = v
		}
	}
	if !reflect.DeepEqual(g, w) {
		t.Fatalf("%s lost settings:\n got  %v\n want %v", path, g, w)
	}
}

func TestEveryCopyPathKeepsTheKind(t *testing.T) {
	e := kindsEnv(t)
	llm := fakeOpenAI(t)
	ann, orbit := e.signUp(t, "ann@example.com")
	bob, bobOrbit := e.signUp(t, "bob@example.com")
	_, b := e.do(t, "POST", orbit+"/providers", ann, map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "sk-test-000000", "name": "Main"})
	cred := b["provider"].(map[string]any)["id"].(string)
	_, b = e.do(t, "POST", bobOrbit+"/providers", bob, map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "sk-test-000000", "name": "Main"})
	// Bob's orbit has the same skill under another id: matched by name.
	if resp, b := e.upload(t, bobOrbit+"/skills/upload", bob, "SKILL.md", []byte(apiSkill)); resp.StatusCode != 201 {
		t.Fatalf("bob skill: %d %v", resp.StatusCode, b)
	}
	apps := makeKinds(t, e, ann, orbit, cred, true)

	for kind, app := range apps {
		want := snapshot(t, e, ann, orbit, app.id)
		if want["kind"] != kind {
			t.Fatalf("%s: the source is %v", kind, want["kind"])
		}

		// Export and import, in the same orbit and in another one.
		status, file, hdr := e.getRaw(t, orbit+"/apps/"+app.id+"/blueprint", ann)
		if status != 200 || !strings.Contains(hdr.Get("Content-Type"), "yaml") {
			t.Fatalf("%s export: %d", kind, status)
		}
		if !strings.Contains(file, "kind: "+kind) || strings.Contains(file, app.id) {
			t.Fatalf("%s export lacks its kind or leaks an id:\n%s", kind, file)
		}
		if kind == "agent" {
			// The file's name is listed, nothing else of it.
			if !strings.Contains(file, "notes.md") || strings.Contains(file, "Coffee costs") {
				t.Fatalf("agent export and files:\n%s", file)
			}
		}
		resp, got := e.do(t, "POST", orbit+"/blueprints", ann, map[string]string{"blueprint": file, "name": "Imported " + kind})
		if resp.StatusCode != 201 {
			t.Fatalf("%s import: %d %v", kind, resp.StatusCode, got)
		}
		sameKindSettings(t, kind+" import", snapshot(t, e, ann, orbit, got["id"].(string)), want, false)
		if kind == "agent" {
			// The import says what did not travel.
			var noted bool
			for _, w := range got["warnings"].([]any) {
				m := w.(map[string]any)
				noted = noted || m["what"] == "file" && m["name"] == "notes.md"
			}
			if !noted {
				t.Fatalf("agent import does not mention its file: %v", got["warnings"])
			}
			if f := snapshot(t, e, ann, orbit, got["id"].(string))["files"]; len(f.([]string)) != 0 {
				t.Fatalf("a file travelled: %v", f)
			}
		}
		resp, got = e.do(t, "POST", bobOrbit+"/blueprints", bob, map[string]string{"blueprint": file})
		if resp.StatusCode != 201 {
			t.Fatalf("%s import elsewhere: %d %v", kind, resp.StatusCode, got)
		}
		elsewhere := snapshot(t, e, bob, bobOrbit, got["id"].(string))
		delete(elsewhere, "model")
		w2 := map[string]any{}
		for k, v := range want {
			if k != "model" {
				w2[k] = v
			}
		}
		sameKindSettings(t, kind+" import in another orbit", elsewhere, w2, false)

		// Duplicate: the same, and an agent's files come along.
		resp, got = e.do(t, "POST", orbit+"/assistants/"+app.id+"/duplicate", ann, map[string]string{})
		if resp.StatusCode != 201 || !strings.HasSuffix(got["name"].(string), "(copy)") {
			t.Fatalf("%s duplicate: %d %v", kind, resp.StatusCode, got)
		}
		dup := got["id"].(string)
		sameKindSettings(t, kind+" duplicate", snapshot(t, e, ann, orbit, dup), want, true)
		if _, pub := e.do(t, "GET", orbit+"/assistants/"+dup, ann, nil); pub["live"] != nil {
			t.Fatalf("a copy must start as a draft: %v", pub["live"])
		}

		// Save as a template, then use it.
		resp, got = e.do(t, "POST", orbit+"/apps/"+app.id+"/template", ann, map[string]any{})
		tpl, _ := got["template"].(map[string]any)
		if resp.StatusCode != 201 || tpl["app_kind"] != kind {
			t.Fatalf("%s publish: %d %v", kind, resp.StatusCode, got)
		}
		tid := tpl["id"].(string)
		_, detail := e.do(t, "GET", orbit+"/templates/"+tid, ann, nil)
		settings := detail["preview"].(map[string]any)["settings"].(map[string]any)
		if settings["kind"] != kind {
			t.Fatalf("%s template preview: %v", kind, settings)
		}
		resp, got = e.do(t, "POST", orbit+"/templates/"+tid+"/use", ann, map[string]any{"name": "From template " + kind})
		if resp.StatusCode != 201 {
			t.Fatalf("%s use: %d %v", kind, resp.StatusCode, got)
		}
		sameKindSettings(t, kind+" template use", snapshot(t, e, ann, orbit, got["id"].(string)), want, false)
		if kind == "agent" {
			var noted bool
			for _, n := range got["setup"].([]any) {
				noted = noted || n.(map[string]any)["code"] == "agent_file"
			}
			if !noted {
				t.Fatalf("template use does not mention the file: %v", got["setup"])
			}
		}
	}
}

func TestBlueprintWithoutKindIsAPlainAssistant(t *testing.T) {
	e := newCatalogEnv(t)
	ann, orbit := e.signUp(t, "ann@example.com")
	// An export made before kinds existed: no kind in the config.
	old := "mercury: blueprint/1\nkind: assistant\nname: Old\nconfig:\n  prompt: Hello {{who}}\n  history_tokens: 4000\n"
	resp, b := e.do(t, "POST", orbit+"/blueprints", ann, map[string]string{"blueprint": old})
	if resp.StatusCode != 201 {
		t.Fatalf("import: %d %v", resp.StatusCode, b)
	}
	_, a := e.do(t, "GET", orbit+"/assistants/"+b["id"].(string), ann, nil)
	cfg := a["config"].(map[string]any)
	if cfg["kind"] != nil && cfg["kind"] != "" || cfg["profile"] != nil {
		t.Fatalf("a plain assistant got a kind: %v", cfg)
	}
	if cfg["prompt"] != "Hello {{who}}" {
		t.Fatalf("prompt %v", cfg["prompt"])
	}
	// Settings that only a kind has, with no kind, are refused, not guessed.
	bad := "mercury: blueprint/1\nkind: assistant\nname: Odd\nconfig:\n  prompt: x\n  completion:\n    main_variable: x\n"
	if resp, _ := e.do(t, "POST", orbit+"/blueprints", ann, map[string]string{"blueprint": bad}); resp.StatusCode != 422 {
		t.Fatalf("completion settings without a kind: %d", resp.StatusCode)
	}
	unknown := "mercury: blueprint/1\nkind: assistant\nname: Odd\nconfig:\n  prompt: x\n  kind: wizard\n"
	if resp, _ := e.do(t, "POST", orbit+"/blueprints", ann, map[string]string{"blueprint": unknown}); resp.StatusCode != 422 {
		t.Fatalf("unknown kind: %d", resp.StatusCode)
	}
}

func TestDuplicateRoles(t *testing.T) {
	e := newCatalogEnv(t)
	ann, orbit := e.signUp(t, "ann@example.com")
	viewer := e.member(t, ann, orbit, "vi@example.com", "viewer")
	_, b := e.do(t, "POST", orbit+"/text-generators", ann, map[string]string{"name": "Slogans"})
	id := b["id"].(string)
	if resp, _ := e.do(t, "POST", orbit+"/assistants/"+id+"/duplicate", viewer, map[string]string{}); resp.StatusCode != 403 {
		t.Fatalf("viewer duplicate: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", orbit+"/assistants/"+id+"/duplicate", "", map[string]string{}); resp.StatusCode != 401 {
		t.Fatalf("anonymous duplicate: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", orbit+"/assistants/nope/duplicate", ann, map[string]string{}); resp.StatusCode != 404 {
		t.Fatalf("missing: %d", resp.StatusCode)
	}
	// The copy of a copy keeps within the 80 characters a name may have.
	long := strings.Repeat("я", 78)
	_, b = e.do(t, "POST", orbit+"/assistants", ann, map[string]string{"name": long})
	resp, got := e.do(t, "POST", orbit+"/assistants/"+b["id"].(string)+"/duplicate", ann, map[string]string{})
	if resp.StatusCode != 201 || len([]rune(got["name"].(string))) > 80 {
		t.Fatalf("long name: %d %v", resp.StatusCode, got)
	}
}

// The template file of a publication reads back as the same kind of app.
func TestPublicationFileKeepsTheKind(t *testing.T) {
	me := newMarketEnv(t, false)
	// This environment's providers cannot be stored (its keyring is the plugins'), so the apps have no model.
	cred := ""
	apps := makeKinds(t, me.env, me.ann, me.orbit, cred, false)
	for kind, app := range apps {
		want := snapshot(t, me.env, me.ann, me.orbit, app.id)
		resp, b := me.do(t, "POST", me.orbit+"/apps/"+app.id+"/template", me.ann, map[string]any{})
		if resp.StatusCode != 201 {
			t.Fatalf("%s publish: %d %v", kind, resp.StatusCode, b)
		}
		tid := b["template"].(map[string]any)["id"].(string)
		resp, ex := me.do(t, "GET", me.orbit+"/marketplace/publications/"+tid+"/export", me.ann, nil)
		if resp.StatusCode != 200 {
			t.Fatalf("%s export: %d %v", kind, resp.StatusCode, ex)
		}
		file := []byte(ex["file"].(string))
		tpl, err := blueprint.ParseTemplate(file, "remote")
		if err != nil || tpl.AppKind != kind {
			t.Fatalf("%s: the shared file reads back as %q: %v", kind, tpl.AppKind, err)
		}
		// Install from the marketplace.
		resp, b = me.do(t, "POST", me.orbit+"/marketplace/"+tid+"/install", me.ann, map[string]any{"name": "Installed " + kind})
		if resp.StatusCode != 201 {
			t.Fatalf("%s install: %d %v", kind, resp.StatusCode, b)
		}
		sameKindSettings(t, kind+" marketplace install", snapshot(t, me.env, me.ann, me.orbit, b["template"].(map[string]any)["id"].(string)), want, false)
	}
}
