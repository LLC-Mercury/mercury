package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mercury/internal/egress"
	"mercury/internal/events"
	"mercury/internal/identity"
	"mercury/internal/jobs"
	"mercury/internal/library"
	"mercury/internal/metrics"
	"mercury/internal/secrets"
	"mercury/internal/store"
	"mercury/internal/studio"
)

const sourcesTestToken = "ntn_abcdefghijklmnopqrstuvwxyz0123456789"

// newSourcesEnv is newEnv with libraries and their sources; the site and
// Notion are fakes on 127.0.0.1.
func newSourcesEnv(t *testing.T) (*env, string) {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	rand.Read(key)
	kr, _ := secrets.NewKeyring(key)
	ids, err := identity.NewService(db, kr, identity.NewPasswordHasher(2), nil)
	if err != nil {
		t.Fatal(err)
	}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			io.WriteString(w, `<html><title>Help</title><body><main><h1>Help</h1><p>Hello.</p><a href="/faq">FAQ</a></main></body></html>`)
		case "/faq":
			io.WriteString(w, `<html><title>FAQ</title><body><main><p>Answers.</p></main></body></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(site.Close)
	notion := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+sourcesTestToken {
			w.WriteHeader(401)
			io.WriteString(w, `{"object":"error","code":"unauthorized","message":"API token is invalid."}`)
			return
		}
		switch r.URL.Path {
		case "/v1/users/me":
			io.WriteString(w, `{"object":"user","type":"bot","bot":{"workspace_name":"Acme"}}`)
		case "/v1/search":
			io.WriteString(w, `{"object":"list","results":[{"object":"page","id":"11111111-1111-1111-1111-111111111111","url":"https://www.notion.so/x",
				"last_edited_time":"2026-01-01T00:00:00.000Z","parent":{"type":"workspace","workspace":true},
				"properties":{"Name":{"type":"title","title":[{"plain_text":"Wiki"}]}}}],"has_more":false,"next_cursor":null}`)
		case "/v1/blocks/11111111-1111-1111-1111-111111111111/children":
			io.WriteString(w, `{"object":"list","results":[{"id":"b","type":"paragraph","has_children":false,"paragraph":{"rich_text":[{"plain_text":"Wiki text"}]}}],"has_more":false}`)
		default:
			w.WriteHeader(404)
			io.WriteString(w, `{"object":"error","code":"object_not_found","message":"nope"}`)
		}
	}))
	t.Cleanup(notion.Close)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st := studio.New(db, kr, ids, egress.NewClient(egress.Options{AllowPrivate: true}), nil)
	q := jobs.NewQueue(db, log)
	lib := library.New(db, ids, st, q, library.Options{FilesDir: filepath.Join(t.TempDir(), "files"), Log: log})
	lib.EnableSources(library.SourceOptions{Keys: kr, Client: egress.NewClient(egress.Options{AllowPrivate: true}),
		NotionURL: notion.URL, Interval: time.Millisecond})
	runCtx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	go q.Run(runCtx, 2)
	d := Deps{
		Log: log, DB: db, Identity: ids, Bus: events.NewBus(64), Studio: st, Library: lib, Metrics: metrics.New(),
		SPA: http.NotFoundHandler(), Version: "test", PublicURL: "http://localhost", AllowSignup: true,
	}
	srv := httptest.NewServer(New(d))
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	return &env{srv: srv, client: &http.Client{Jar: jar}}, site.URL
}

// waitIdle polls a source until its sync ends.
func (e *env) waitIdle(t *testing.T, list, owner, id string) map[string]any {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		_, body := e.do(t, "GET", list, owner, nil)
		for _, s := range body["data"].([]any) {
			src := s.(map[string]any)
			if src["id"] == id && src["status"] != "syncing" {
				return src
			}
		}
	}
	t.Fatal("sync did not finish")
	return nil
}

func TestLibrarySourcesOverHTTP(t *testing.T) {
	e, site := newSourcesEnv(t)
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	ann := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", ann, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	viewer := e.member(t, ann, orbit, "vi@example.com", "viewer")
	editor := e.member(t, ann, orbit, "ed@example.com", "editor")
	_, l := e.do(t, "POST", orbit+"/libraries", editor, map[string]string{"name": "Help"})
	lib := orbit + "/libraries/" + l["id"].(string)
	sources := lib + "/sources"

	if resp, body := e.do(t, "GET", sources, viewer, nil); resp.StatusCode != 200 || len(body["data"].([]any)) != 0 {
		t.Fatalf("viewer list: %d %v", resp.StatusCode, body)
	}
	web := map[string]any{"kind": "web", "config": map[string]any{"url": site + "/", "max_depth": 1}}
	for _, path := range []string{sources, sources + "/preview"} {
		if resp, _ := e.do(t, "POST", path, viewer, web); resp.StatusCode != 403 {
			t.Errorf("viewer %s: %d", path, resp.StatusCode)
		}
	}
	if resp, _ := e.do(t, "GET", sources, "", nil); resp.StatusCode != 401 {
		t.Fatalf("anonymous: %d", resp.StatusCode)
	}

	// preview, then add
	resp, body := e.do(t, "POST", sources+"/preview", editor, web)
	if resp.StatusCode != 200 || body["title"] != "Help" || len(body["urls"].([]any)) != 2 {
		t.Fatalf("preview: %d %v", resp.StatusCode, body)
	}
	resp, body = e.do(t, "POST", sources, editor, web)
	if resp.StatusCode != 201 || body["kind"] != "web" || body["name"] != "127.0.0.1" {
		t.Fatalf("create: %d %v", resp.StatusCode, body)
	}
	webID := body["id"].(string)
	src := e.waitIdle(t, sources, viewer, webID)
	if src["status"] != "idle" || src["pages"].(float64) != 2 {
		t.Fatalf("web sync: %v", src)
	}
	_, docs := e.do(t, "GET", lib+"/documents", viewer, nil)
	if len(docs["data"].([]any)) != 2 {
		t.Fatalf("documents: %v", docs)
	}
	for _, d := range docs["data"].([]any) {
		doc := d.(map[string]any)
		if doc["source_id"] != webID || !strings.HasPrefix(doc["source_url"].(string), site) {
			t.Fatalf("document without its source: %v", doc)
		}
	}

	// notion: the token goes in and never comes out
	resp, body = e.do(t, "POST", sources, editor, map[string]any{"kind": "notion", "token": sourcesTestToken, "schedule": "weekly"})
	raw, _ := json.Marshal(body)
	if resp.StatusCode != 201 || body["has_token"] != true || body["name"] != "Acme" || strings.Contains(string(raw), sourcesTestToken) || body["next_sync_at"] == nil {
		t.Fatalf("notion create: %d %s", resp.StatusCode, raw)
	}
	notionID := body["id"].(string)
	e.waitIdle(t, sources, viewer, notionID)
	resp, all := e.do(t, "GET", sources, viewer, nil)
	raw, _ = json.Marshal(all)
	if strings.Contains(string(raw), sourcesTestToken) || strings.Contains(string(raw), "sealed") || len(all["data"].([]any)) != 2 {
		t.Fatalf("list: %s", raw)
	}

	// change, sync, delete
	one := sources + "/" + webID
	if resp, _ := e.do(t, "PATCH", one, viewer, map[string]any{"schedule": "daily"}); resp.StatusCode != 403 {
		t.Fatalf("viewer patch: %d", resp.StatusCode)
	}
	if resp, body := e.do(t, "PATCH", one, editor, map[string]any{"schedule": "daily", "name": "Help site"}); resp.StatusCode != 200 ||
		body["schedule"] != "daily" || body["name"] != "Help site" || body["next_sync_at"] == nil {
		t.Fatalf("patch: %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, "PATCH", one, editor, map[string]any{"kind": "notion"}); resp.StatusCode != 422 {
		t.Fatalf("kind change: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", one+"/sync", viewer, nil); resp.StatusCode != 403 {
		t.Fatalf("viewer sync: %d", resp.StatusCode)
	}
	if resp, body := e.do(t, "POST", one+"/sync", editor, nil); resp.StatusCode != 202 || body["status"] != "syncing" {
		t.Fatalf("sync: %d %v", resp.StatusCode, body)
	}
	// a second sync waits for the first; on a fast machine the first may be over already
	if resp, body := e.do(t, "POST", one+"/sync", editor, nil); resp.StatusCode == 409 {
		if body["error"].(map[string]any)["code"] != "source_busy" {
			t.Fatalf("second sync: %v", body)
		}
	} else if resp.StatusCode != 202 {
		t.Fatalf("second sync: %d %v", resp.StatusCode, body)
	}
	e.waitIdle(t, sources, viewer, webID)
	if resp, _ := e.do(t, "DELETE", one, viewer, nil); resp.StatusCode != 403 {
		t.Fatalf("viewer delete: %d", resp.StatusCode)
	}
	if resp, body := e.do(t, "DELETE", one, editor, nil); resp.StatusCode != 200 || body["removed_documents"].(float64) != 2 {
		t.Fatalf("delete: %d %v", resp.StatusCode, body)
	}
	_, docs = e.do(t, "GET", lib+"/documents", viewer, nil)
	if len(docs["data"].([]any)) != 1 { // the Notion page stays
		t.Fatalf("documents after delete: %v", docs)
	}
	if resp, _ := e.do(t, "DELETE", one, editor, nil); resp.StatusCode != 404 {
		t.Fatalf("delete again: %d", resp.StatusCode)
	}

	// previews, syncs and new sources share a budget per orbit
	limited := false
	for i := 0; i < 12 && !limited; i++ {
		resp, _ := e.do(t, "POST", sources+"/preview", editor, web)
		limited = resp.StatusCode == 429
	}
	if !limited {
		t.Fatal("previews are not rate limited")
	}
	if resp, _ := e.do(t, "GET", sources, viewer, nil); resp.StatusCode != 200 {
		t.Fatal("reading is limited too")
	}
}

func TestLibrarySourcesValidation(t *testing.T) {
	e, _ := newSourcesEnv(t)
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	ann := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", ann, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	_, l := e.do(t, "POST", orbit+"/libraries", ann, map[string]string{"name": "Help"})
	sources := orbit + "/libraries/" + l["id"].(string) + "/sources"
	editor := ann
	// validation
	for _, bad := range []map[string]any{
		{"kind": "ftp"},
		{"kind": "web", "config": map[string]any{"url": "ftp://example.com"}},
		{"kind": "web", "config": map[string]any{"url": "https://example.com", "max_pages": 0}},
		{"kind": "web", "config": map[string]any{"url": "https://example.com"}, "schedule": "hourly"},
		{"kind": "notion", "token": "not-a-token"},
	} {
		if resp, body := e.do(t, "POST", sources, editor, bad); resp.StatusCode != 422 {
			t.Errorf("%v: %d %v", bad, resp.StatusCode, body)
		}
	}
	if resp, body := e.do(t, "POST", sources, editor, map[string]any{"kind": "notion", "token": "secret_wrongwrongwrongwrongwrongwrong"}); resp.StatusCode != 422 ||
		body["error"].(map[string]any)["code"] != "notion_unauthorized" {
		t.Fatalf("bad notion token: %d %v", resp.StatusCode, body)
	}

	if resp, _ := e.do(t, "POST", orbit+"/libraries/nope/sources", editor, map[string]any{"kind": "web"}); resp.StatusCode != 404 {
		t.Fatalf("unknown library: %d", resp.StatusCode)
	}
}
