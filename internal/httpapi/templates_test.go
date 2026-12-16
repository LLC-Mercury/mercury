package httpapi

import (
	"context"
	"crypto/rand"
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
	"mercury/internal/secrets"
	"mercury/internal/studio"
)

func newTemplatesEnv(t *testing.T) *env {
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
	})
}

func TestTemplateGallery(t *testing.T) {
	e := newTemplatesEnv(t)
	llm := fakeOpenAI(t)
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	owner := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", owner, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	viewer := e.member(t, owner, orbit, "vi@example.com", "viewer")
	editor := e.member(t, owner, orbit, "ed@example.com", "editor")
	_, body := e.do(t, "POST", orbit+"/providers", owner, map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "sk-test-000000", "name": "Main"})
	cred := body["provider"].(map[string]any)["id"].(string)

	// Anyone signed in sees the gallery; nobody else does.
	if resp, _ := e.do(t, "GET", "/api/v1/templates", "", nil); resp.StatusCode != 401 {
		t.Fatalf("anonymous list: %d", resp.StatusCode)
	}
	resp, body := e.do(t, "GET", "/api/v1/templates", viewer, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("list: %d %v", resp.StatusCode, body)
	}
	cards := body["data"].([]any)
	if len(cards) < 10 || body["remote"].(map[string]any)["enabled"] != false {
		t.Fatalf("list: %d cards, remote %v", len(cards), body["remote"])
	}
	for _, c := range cards {
		card := c.(map[string]any)
		if card["graph"] != nil || card["config"] != nil || card["title"].(map[string]any)["ru"] == "" || card["category"] == "" {
			t.Fatalf("card %v", card)
		}
	}
	resp, body = e.do(t, "GET", "/api/v1/templates/ticket-triage?lang=en", viewer, nil)
	pv, _ := body["preview"].(map[string]any)
	if resp.StatusCode != 200 || pv == nil || len(pv["steps"].([]any)) < 5 || len(pv["inputs"].([]any)) != 2 {
		t.Fatalf("preview: %d %v", resp.StatusCode, body)
	}
	resp, body = e.do(t, "GET", "/api/v1/templates/support-kb", viewer, nil)
	if resp.StatusCode != 200 || body["preview"].(map[string]any)["settings"].(map[string]any)["strict"] != true {
		t.Fatalf("assistant preview: %d %v", resp.StatusCode, body)
	}
	if resp, _ = e.do(t, "GET", "/api/v1/templates/nope", viewer, nil); resp.StatusCode != 404 {
		t.Fatalf("unknown template: %d", resp.StatusCode)
	}

	use := func(tok, id string, in map[string]any) (*http.Response, map[string]any) {
		return e.do(t, "POST", orbit+"/templates/"+id+"/use", tok, in)
	}
	// Editors and above use templates; viewers do not.
	if resp, _ = use(viewer, "support-kb", map[string]any{"credential_id": cred, "model": "tiny"}); resp.StatusCode != 403 {
		t.Fatalf("viewer use: %d", resp.StatusCode)
	}
	if resp, _ = use("", "support-kb", nil); resp.StatusCode != 401 {
		t.Fatalf("anonymous use: %d", resp.StatusCode)
	}
	if resp, _ = use(editor, "nope", nil); resp.StatusCode != 404 {
		t.Fatalf("use unknown: %d", resp.StatusCode)
	}
	for _, bad := range []map[string]any{{"credential_id": "ghost", "model": "m"}, {"credential_id": cred}, {"model": "tiny"}, {"embedding_credential_id": cred}} {
		if resp, body = use(editor, "support-kb", bad); resp.StatusCode != 422 {
			t.Fatalf("bad body %v: %d %v", bad, resp.StatusCode, body)
		}
	}

	// Without a model the app is still made, and the response says what is left.
	resp, body = use(editor, "support-kb", nil)
	if resp.StatusCode != 201 || body["kind"] != "assistant" {
		t.Fatalf("use without model: %d %v", resp.StatusCode, body)
	}
	codes := map[string]bool{}
	for _, n := range body["setup"].([]any) {
		codes[n.(map[string]any)["code"].(string)] = true
	}
	if !codes["chat_model"] || !codes["knowledge_base"] || !codes["upload_documents"] {
		t.Fatalf("setup %v", body["setup"])
	}

	// Every template, with a model and an embedding model chosen.
	for _, c := range cards {
		id := c.(map[string]any)["id"].(string)
		t.Run(id, func(t *testing.T) {
			resp, body := use(editor, id, map[string]any{"credential_id": cred, "model": "tiny",
				"embedding_credential_id": cred, "embedding_model": "tiny", "lang": "en"})
			if resp.StatusCode != 201 {
				t.Fatalf("use: %d %v", resp.StatusCode, body)
			}
			appID, kind := body["id"].(string), body["kind"].(string)
			for _, n := range body["setup"].([]any) {
				if code := n.(map[string]any)["code"]; code == "chat_model" || code == "embedding_model" {
					t.Errorf("setup still asks for %v", code)
				}
			}
			needsLibrary := false
			for _, n := range c.(map[string]any)["needs"].([]any) {
				needsLibrary = needsLibrary || n == "knowledge_base"
			}
			if needsLibrary && body["library_id"] == nil {
				t.Errorf("no knowledge base made: %v", body)
			}
			if kind == "assistant" {
				_, got := e.do(t, "GET", orbit+"/assistants/"+appID, editor, nil)
				cfg := got["config"].(map[string]any)
				if cfg["credential_id"] != cred || cfg["model"] != "tiny" {
					t.Fatalf("assistant %v", got)
				}
				if needsLibrary && len(cfg["knowledge"].(map[string]any)["libraries"].([]any)) != 1 {
					t.Fatalf("knowledge %v", cfg["knowledge"])
				}
				return
			}
			_, got := e.do(t, "GET", orbit+"/flows/"+appID, editor, nil)
			fk := "flow"
			if kind == "chat_flow" {
				fk = "chat"
			}
			_, v := e.do(t, "POST", orbit+"/flows/validate", editor, map[string]any{"kind": fk, "graph": got["graph"]})
			for _, i := range v["issues"].([]any) {
				if im := i.(map[string]any); im["severity"] == "error" {
					t.Errorf("issue %v", im)
				}
			}
		})
	}
	// The knowledge base of a Q&A template is made in that mode.
	_, libs := e.do(t, "GET", orbit+"/libraries", editor, nil)
	modes := map[string]int{}
	for _, l := range libs["data"].([]any) {
		modes[l.(map[string]any)["chunks"].(map[string]any)["mode"].(string)]++
	}
	if modes["qa"] != 1 || modes["parent_child"] != 1 {
		t.Fatalf("library modes %v", modes)
	}

	// An existing knowledge base can be picked instead of making one.
	_, lib := e.do(t, "POST", orbit+"/libraries", owner, map[string]any{"name": "Mine"})
	resp, body = use(editor, "doc-qa-flow", map[string]any{"credential_id": cred, "model": "tiny", "library_id": lib["id"]})
	if resp.StatusCode != 201 || body["library_id"] != nil {
		t.Fatalf("existing library: %d %v", resp.StatusCode, body)
	}
	if resp, _ = use(editor, "doc-qa-flow", map[string]any{"library_id": "ghost"}); resp.StatusCode != 422 {
		t.Fatalf("ghost library: %d", resp.StatusCode)
	}
}

func TestRemoteTemplates(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			w.Write([]byte(`{"templates":[{"id":"remote-bot","url":"bot.yaml"},{"id":"remote-bad","url":"bad.yaml"}]}`))
		case "/bot.yaml":
			w.Write([]byte(`mercury: blueprint/1
kind: assistant
name: Remote bot
config: {prompt: "Hello", credential_id: "", model: ""}
gallery:
  id: remote-bot
  category: content
  title: {ru: "Удалённый бот", en: "Remote bot"}
  description: {ru: "Из каталога", en: "From the catalog"}
`))
		case "/bad.yaml":
			// A flow with a loop that holds nothing: the flow checker refuses it.
			w.Write([]byte(`mercury: blueprint/1
kind: flow
name: Bad
graph:
  nodes:
    - {id: start, type: start, data: {inputs: []}}
    - {id: each, type: loop, data: {items: "{{start.x}}"}}
  edges: [{source: start, target: each}]
gallery:
  id: remote-bad
  category: data
  title: {ru: "Плохой", en: "Bad"}
  description: {ru: "Ошибка", en: "Broken"}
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
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	owner := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", owner, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)

	_, body := e.do(t, "GET", "/api/v1/templates", owner, nil)
	rem := body["remote"].(map[string]any)
	var found map[string]any
	for _, c := range body["data"].([]any) {
		if c.(map[string]any)["source"] == "remote" {
			if found != nil {
				t.Fatalf("two remote cards")
			}
			found = c.(map[string]any)
		}
	}
	if rem["enabled"] != true || rem["skipped"].(float64) != 1 || found == nil || found["id"] != "remote-bot" {
		t.Fatalf("remote %v card %v", rem, found)
	}
	resp, body := e.do(t, "POST", orbit+"/templates/remote-bot/use", owner, map[string]any{})
	if resp.StatusCode != 201 || body["kind"] != "assistant" || !strings.Contains(body["name"].(string), "Remote") {
		t.Fatalf("use remote: %d %v", resp.StatusCode, body)
	}
	if resp, _ = e.do(t, "GET", "/api/v1/templates/remote-bad", owner, nil); resp.StatusCode != 404 {
		t.Fatalf("invalid remote template is listed: %d", resp.StatusCode)
	}
}

// knownToolbox accepts the built-in tools; the templates only need them to be known.
type knownToolbox struct{}

func (knownToolbox) Known(_ context.Context, _, id string) (bool, error) {
	return id == connector.Builtin, nil
}

func (knownToolbox) Bind(context.Context, string, []studio.ToolRef) ([]studio.AgentTool, error) {
	return nil, nil
}
