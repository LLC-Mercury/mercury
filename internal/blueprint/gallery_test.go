package blueprint_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mercury/internal/blueprint"
	"mercury/internal/egress"
	"mercury/internal/flow"
	"mercury/internal/studio"
)

var testOrbit = blueprint.Orbit{
	Connectors: []blueprint.Item{{ID: "builtin", Kind: "builtin", Name: "Mercury"}},
}

// checkBody imports a rendered template and checks what it makes, the way a
// use of the template would after the model and a knowledge base are chosen.
func checkBody(t *testing.T, tpl *blueprint.Template, lang string) []flow.Issue {
	t.Helper()
	text, err := tpl.Render(lang)
	if err != nil {
		t.Fatal(err)
	}
	p, err := blueprint.Import(text, testOrbit)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if p.Kind != tpl.Kind || strings.TrimSpace(p.Name) == "" {
		t.Fatalf("kind %q name %q", p.Kind, p.Name)
	}
	for _, w := range p.Warnings {
		t.Errorf("warning %+v", w)
	}
	body, err := blueprint.FillModels(p.Body, "cred", "model")
	if err != nil {
		t.Fatal(err)
	}
	if tpl.Wants("knowledge_base") {
		if body, err = blueprint.BindLibraries(body, []string{"lib"}); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(string(body), "{ru:") || strings.Contains(string(body), `"ru":`) {
		t.Errorf("an untranslated pair is left in the body")
	}
	if tpl.Kind == "assistant" {
		cfg := studio.NewConfig()
		if err := json.Unmarshal(body, &cfg); err != nil {
			t.Fatalf("assistant settings: %v", err)
		}
		if cfg.CredentialID != "cred" || strings.TrimSpace(cfg.Prompt) == "" {
			t.Errorf("config %+v", cfg)
		}
		for _, tool := range cfg.Agent.Tools {
			if tool.Connector != "builtin" {
				t.Errorf("tool connector %q", tool.Connector)
			}
		}
		if tpl.Wants("knowledge_base") && len(cfg.Knowledge.Libraries) != 1 {
			t.Errorf("knowledge %+v", cfg.Knowledge)
		}
		return nil
	}
	g, err := flow.ParseGraph(body)
	if err != nil {
		t.Fatal(err)
	}
	kind := "flow"
	if tpl.Kind == "chat_flow" {
		kind = "chat"
	}
	return flow.Check(g, kind)
}

func TestBuiltinTemplates(t *testing.T) {
	list, err := blueprint.Builtin()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) < 10 || len(list) > 14 {
		t.Fatalf("%d templates", len(list))
	}
	cats := map[string]bool{}
	for _, tpl := range list {
		cats[tpl.Category] = true
		for _, lang := range []string{"ru", "en"} {
			t.Run(tpl.ID+"/"+lang, func(t *testing.T) {
				for _, i := range checkBody(t, tpl, lang) {
					if i.Severity == "error" || i.Code == "unreachable" || i.Code == "unknown_ref" {
						t.Errorf("%s %s %s %s: %s", i.Severity, i.Code, i.Node, i.Field, i.Message)
					}
				}
				if lang == "en" && tpl.Title.EN == tpl.Title.RU {
					t.Errorf("no English title")
				}
			})
		}
		pv, err := tpl.Preview("ru")
		if err != nil || (pv.Settings == nil && len(pv.Steps) == 0) {
			t.Errorf("%s preview %+v %v", tpl.ID, pv, err)
		}
	}
	for _, c := range blueprint.Categories {
		if !cats[c] {
			t.Errorf("no template in category %s", c)
		}
	}
}

func TestRenderPicksLanguage(t *testing.T) {
	list, _ := blueprint.Builtin()
	var support *blueprint.Template
	for _, tpl := range list {
		if tpl.ID == "support-kb" {
			support = tpl
		}
	}
	ru, _ := support.Render("ru")
	en, _ := support.Render("en")
	if !strings.Contains(string(ru), "Здравствуйте") || strings.Contains(string(ru), "Hello!") ||
		!strings.Contains(string(en), "Hello!") || strings.Contains(string(en), "Здравствуйте") {
		t.Fatalf("greeting:\nru %s\nen %s", ru, en)
	}
}

const goodTemplate = `mercury: blueprint/1
kind: assistant
name: Remote bot
config: {prompt: "Hi", credential_id: "", model: ""}
gallery:
  id: %s
  category: content
  title: {ru: "Удалённый", en: "Remote"}
  description: {ru: "Описание", en: "Description"}
`

func catalog(t *testing.T, handler http.HandlerFunc) (*blueprint.Remote, *int) {
	t.Helper()
	hits := new(int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*hits++
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return &blueprint.Remote{URL: srv.URL + "/index.json", Client: egress.NewClient(egress.Options{AllowPrivate: true}),
		Taken: map[string]bool{"support-kb": true}}, hits
}

func TestRemoteCatalog(t *testing.T) {
	big := strings.Repeat("x", blueprint.MaxTemplateBytes+10)
	r, hits := catalog(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/index.json":
			w.Write([]byte(`{"templates":[{"id":"remote-one","url":"one.yaml"},{"id":"huge","url":"huge.yaml"},
				{"id":"broken","url":"broken.yaml"},{"id":"support-kb","url":"taken.yaml"},{"id":"gone","url":"missing.yaml"},
				{"id":"wrong-id","url":"one.yaml"}]}`))
		case "/one.yaml":
			w.Write([]byte(strings.Replace(goodTemplate, "%s", "remote-one", 1)))
		case "/taken.yaml":
			w.Write([]byte(strings.Replace(goodTemplate, "%s", "support-kb", 1)))
		case "/huge.yaml":
			w.Write([]byte(big))
		case "/broken.yaml":
			w.Write([]byte("mercury: blueprint/1\nkind: assistant\nconfig: {}\ngallery: {id: broken, category: nonsense, title: {ru: a}, description: {ru: b}}\n"))
		default:
			http.NotFound(w, req)
		}
	})
	res := r.List(t.Context())
	if res.Err != nil || len(res.Templates) != 1 || res.Templates[0].ID != "remote-one" || res.Templates[0].Source != "remote" || res.Skipped != 5 {
		t.Fatalf("%+v skipped %d err %v", res.Templates, res.Skipped, res.Err)
	}
	// Cached for an hour, fetched again after.
	first := *hits
	r.List(t.Context())
	if *hits != first {
		t.Fatalf("cache missed: %d then %d requests", first, *hits)
	}
	now := time.Now().Add(61 * time.Minute)
	r.Now = func() time.Time { return now }
	r.List(t.Context())
	if *hits == first {
		t.Fatal("the cache never expires")
	}
	if r.Get(t.Context(), "remote-one") == nil || r.Get(t.Context(), "nope") != nil {
		t.Fatal("get")
	}
}

func TestRemoteCatalogLimits(t *testing.T) {
	// An index over 1 MB is refused; the error is kept and the earlier list stays.
	r, _ := catalog(t, func(w http.ResponseWriter, req *http.Request) {
		w.Write([]byte(`{"templates":[],"pad":"` + strings.Repeat("x", blueprint.MaxIndexBytes) + `"}`))
	})
	if res := r.List(t.Context()); res.Err == nil || len(res.Templates) != 0 {
		t.Fatalf("big index: %+v", res)
	}
	// A failing validator drops the template.
	r, _ = catalog(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/index.json" {
			w.Write([]byte(`{"templates":[{"url":"/t.yaml"}]}`))
			return
		}
		w.Write([]byte(strings.Replace(goodTemplate, "%s", "checked", 1)))
	})
	r.Validate = func(*blueprint.Template) error { return blueprint.ErrTemplate }
	if res := r.List(t.Context()); len(res.Templates) != 0 || res.Skipped != 1 {
		t.Fatalf("validator: %+v", res)
	}
	// A server that is down keeps the last good list.
	down := false
	r, _ = catalog(t, func(w http.ResponseWriter, req *http.Request) {
		if down {
			http.Error(w, "no", 500)
			return
		}
		if req.URL.Path == "/index.json" {
			w.Write([]byte(`{"templates":[{"url":"t.yaml"}]}`))
			return
		}
		w.Write([]byte(strings.Replace(goodTemplate, "%s", "kept", 1)))
	})
	now := time.Now()
	r.Now = func() time.Time { return now }
	if res := r.List(t.Context()); len(res.Templates) != 1 {
		t.Fatalf("first: %+v", res)
	}
	down = true
	now = now.Add(2 * time.Hour)
	if res := r.List(t.Context()); res.Err == nil || len(res.Templates) != 1 {
		t.Fatalf("after outage: %+v", res)
	}
	// Private addresses are blocked by the public client.
	r.Client = egress.NewClient(egress.Options{})
	now = now.Add(2 * time.Hour)
	if res := r.List(t.Context()); res.Err == nil {
		t.Fatal("loopback was reachable")
	}
}

func TestTagsFollowTheLanguage(t *testing.T) {
	list, err := blueprint.Builtin()
	if err != nil {
		t.Fatal(err)
	}
	for _, tpl := range list {
		for _, tag := range tpl.Tags {
			if en := tag.For("en"); en == "" || strings.ContainsAny(en, "абвгдеёжзийклмнопрстуфхцчшщъыьэюя") {
				t.Errorf("%s: tag %+v has no English text", tpl.ID, tag)
			}
			if tag.For("ru") == "" {
				t.Errorf("%s: tag %+v has no Russian text", tpl.ID, tag)
			}
		}
	}
	// A plain tag of a remote template stays in the language it is written in.
	file := `mercury: blueprint/1
kind: assistant
name: X
config: {prompt: hi}
gallery:
  id: x
  category: support
  title: {ru: "Х", en: "X"}
  description: {ru: "Описание", en: "Description"}
  tags: [письма, csv, {ru: "чат", en: "chat"}]
`
	tpl, err := blueprint.ParseTemplate([]byte(file), "remote")
	if err != nil {
		t.Fatal(err)
	}
	if len(tpl.Tags) != 3 || tpl.Tags[0].For("en") != "" || tpl.Tags[0].For("ru") != "письма" ||
		tpl.Tags[1].For("en") != "csv" || tpl.Tags[2].For("en") != "chat" || tpl.Tags[2].For("ru") != "чат" {
		t.Fatalf("tags %+v", tpl.Tags)
	}
}

// A template written out as a file reads back as the same template.
func TestTemplateFileRoundTrip(t *testing.T) {
	list, err := blueprint.Builtin()
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range list {
		file, err := src.File()
		if err != nil {
			t.Fatalf("%s: %v", src.ID, err)
		}
		back, err := blueprint.ParseTemplate(file, "remote")
		if err != nil {
			t.Fatalf("%s does not read back: %v", src.ID, err)
		}
		a, _ := src.Render("en")
		b, _ := back.Render("en")
		if back.ID != src.ID || back.Kind != src.Kind || string(a) != string(b) || len(back.Tags) != len(src.Tags) {
			t.Fatalf("%s changed on the way", src.ID)
		}
	}
}
