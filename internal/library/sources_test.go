package library

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"mercury/internal/billing"
	"mercury/internal/blob"
	"mercury/internal/egress"
	"mercury/internal/identity"
	"mercury/internal/jobs"
	"mercury/internal/secrets"
	"mercury/internal/store/storetest"
)

type srcEnv struct {
	*env
	keys *secrets.Keyring
	now  *clock
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// setupSources is setup with sources on. allowPrivate lets the crawler
// reach the test servers on 127.0.0.1.
func setupSources(t *testing.T, allowPrivate bool, notionURL string) *srcEnv {
	t.Helper()
	return setupSourcesOpts(t, allowPrivate, SourceOptions{NotionURL: notionURL})
}

// setupSourcesOpts is setupSources with more source options (Keys, Client
// and the request interval are filled in).
func setupSourcesOpts(t *testing.T, allowPrivate bool, opt SourceOptions) *srcEnv {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := storetest.Open(ctx, t, "l.db")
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
	dek, _ := kr.NewWrappedDEK()
	db.W.Exec(`INSERT INTO orbits(id, name, created_at) VALUES ('o1', 'Orbit', 0)`)
	db.W.Exec(`INSERT INTO secrets_keys(orbit_id, wrapped_dek, created_at) VALUES ('o1', ?, 0)`, dek)
	q := jobs.NewQueue(db, slog.New(slog.DiscardHandler))
	models := &fakeModels{emb: &fakeEmbedder{dims: 32}}
	clk := &clock{t: time.Now()}
	s := New(db, roles{"owner": identity.RoleOwner, "editor": identity.RoleEditor, "viewer": identity.RoleViewer}, models, q,
		Options{FilesDir: filepath.Join(dir, "files"), Now: clk.Now})
	opt.Keys, opt.Client, opt.Interval = kr, egress.NewClient(egress.Options{AllowPrivate: allowPrivate}), time.Millisecond
	s.EnableSources(opt)
	runCtx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	go q.Run(runCtx, 2)
	return &srcEnv{env: &env{s: s, db: db, models: models, queue: q, orbit: "o1"}, keys: kr, now: clk}
}

func (e *srcEnv) library(t *testing.T) string {
	t.Helper()
	lib, err := e.s.CreateLibrary(context.Background(), e.orbit, "owner", LibraryInput{Name: "Site"})
	if err != nil {
		t.Fatal(err)
	}
	return lib.ID
}

// waitSource waits for the source's sync and its documents' indexing.
func (e *srcEnv) waitSource(t *testing.T, lib, id string) *Source {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		src, err := e.s.source(context.Background(), e.orbit, lib, id)
		if err != nil {
			t.Fatal(err)
		}
		if src.Status != "syncing" {
			e.wait(t, lib)
			return src
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("sync did not finish")
	return nil
}

func (e *srcEnv) sync(t *testing.T, lib, id string) *Source {
	t.Helper()
	if _, err := e.s.SyncSource(context.Background(), e.orbit, lib, id, "editor"); err != nil {
		t.Fatal(err)
	}
	return e.waitSource(t, lib, id)
}

func (e *srcEnv) text(t *testing.T, d Document) string {
	t.Helper()
	b, err := e.s.readFile(d.sha)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func byURL(docs []Document) map[string]Document {
	out := map[string]Document{}
	for _, d := range docs {
		out[d.SourceURL] = d
	}
	return out
}

func sortedKeys(m map[string]Document) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// site is a small website: a docs section with links in every direction.
type site struct {
	srv  *httptest.Server
	mu   sync.Mutex
	hits map[string]int
	body map[string]string // path -> html, changeable between syncs
}

func (s *site) hit(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[path]
}

func (s *site) set(path, html string) {
	s.mu.Lock()
	s.body[path] = html
	s.mu.Unlock()
}

func page(title, body string) string {
	return `<html><head><title>` + title + `</title></head><body><nav><a href="/docs/">Home</a> NAVTEXT</nav><main>` +
		body + `</main><footer>FOOTERTEXT</footer></body></html>`
}

func newSite(t *testing.T) *site {
	s := &site{hits: map[string]int{}, body: map[string]string{}}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.hits[r.URL.Path]++
		body, ok := s.body[r.URL.Path]
		s.mu.Unlock()
		if r.Header.Get("User-Agent") != crawlAgent {
			w.WriteHeader(400)
			return
		}
		switch r.URL.Path {
		case "/robots.txt":
			fmt.Fprintf(w, "User-agent: *\nDisallow: /docs/private\nSitemap: %s/sitemap.xml\n", s.srv.URL)
			return
		case "/sitemap.xml":
			fmt.Fprintf(w, `<?xml version="1.0"?><urlset><url><loc>%[1]s/docs/from-sitemap</loc></url><url><loc>%[1]s/docs/a</loc></url>`+
				`<url><loc>https://elsewhere.example/docs/x</loc></url></urlset>`, s.srv.URL)
			return
		case "/docs/big":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<html><body><main>"))
			w.Write([]byte(strings.Repeat("x", pageMaxBytes+10)))
			return
		case "/docs/picture":
			w.Header().Set("Content-Type", "image/png")
			w.Write([]byte("\x89PNG...."))
			return
		case "/docs/notes":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Write([]byte("# Notes\n\nPlain text notes about returns."))
			return
		case "/docs/old":
			http.Redirect(w, r, "/docs/b", http.StatusMovedPermanently)
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(body))
	}))
	t.Cleanup(s.srv.Close)
	s.body["/docs/"] = page("Docs home", `<h1>Docs</h1><p>Welcome to the docs.</p>
<a href="/docs/a">A</a> <a href="/docs/a#part">A again</a> <a href="/docs/b?utm_source=mail">B</a>
<a href="/docs/old">Old B</a> <a href="/docs/private/secret">Secret</a> <a href="/blog/post">Blog</a>
<a href="/docs/manual.pdf">PDF</a> <a href="/docs/login">Log in</a> <a href="https://elsewhere.example/x">Away</a>
<a href="/docs/big">Big</a> <a href="/docs/picture">Picture</a> <a href="/docs/notes">Notes</a> <a href="mailto:a@b.c">Mail</a>`)
	s.body["/docs/a"] = page("Page A", `<h1>Page A</h1><p>Delivery takes two days.</p><a href="/docs/deep1">Deeper</a>`)
	s.body["/docs/b"] = page("Page B", `<h1>Page B</h1><p>Returns within 14 days.</p>`)
	s.body["/docs/deep1"] = page("Deep 1", `<p>Level two.</p><a href="/docs/deep2">Deeper still</a>`)
	s.body["/docs/deep2"] = page("Deep 2", `<p>Level three.</p>`)
	s.body["/docs/from-sitemap"] = page("From sitemap", `<p>Only the sitemap links here.</p>`)
	s.body["/docs/private/secret"] = page("Secret", `<p>secret</p>`)
	s.body["/blog/post"] = page("Blog", `<p>blog</p>`)
	return s
}

func (e *srcEnv) addWeb(t *testing.T, lib string, cfg map[string]any) *Source {
	t.Helper()
	raw, _ := json.Marshal(cfg)
	src, err := e.s.CreateSource(context.Background(), e.orbit, lib, "editor", SourceInput{Kind: "web", Config: raw})
	if err != nil {
		t.Fatal(err)
	}
	return e.waitSource(t, lib, src.ID)
}

func TestWebSourceCrawl(t *testing.T) {
	e := setupSources(t, true, "")
	s := newSite(t)
	ctx := context.Background()
	lib := e.library(t)
	src := e.addWeb(t, lib, map[string]any{"url": s.srv.URL + "/docs/"})
	if src.Status != "idle" || src.Error != "" {
		t.Fatalf("sync: %s %s", src.Status, src.Error)
	}
	docs, _ := e.s.ListDocuments(ctx, e.orbit, lib, "viewer")
	got := byURL(docs)
	base := s.srv.URL
	want := []string{base + "/docs/", base + "/docs/a", base + "/docs/b", base + "/docs/deep1", base + "/docs/from-sitemap", base + "/docs/notes"}
	sort.Strings(want)
	if strings.Join(sortedKeys(got), " ") != strings.Join(want, " ") {
		t.Fatalf("documents:\n got %v\nwant %v", sortedKeys(got), want)
	}
	// depth 2: deep1 is two links away, deep2 three
	if s.hit("/docs/deep2") != 0 {
		t.Error("crawled deeper than max_depth")
	}
	// robots.txt, other paths, files, log-in pages and other hosts are left alone
	for _, p := range []string{"/docs/private/secret", "/blog/post", "/docs/manual.pdf", "/docs/login"} {
		if s.hit(p) != 0 {
			t.Errorf("%s was requested", p)
		}
	}
	// one fetch per page despite the fragment, tracking parameter, sitemap and redirect
	if s.hit("/docs/a") != 1 || s.hit("/docs/b") != 1 {
		t.Errorf("duplicates fetched: a=%d b=%d", s.hit("/docs/a"), s.hit("/docs/b"))
	}
	// big and non-HTML pages are fetched but skipped
	if s.hit("/docs/big") != 1 || src.Result.Skipped < 2 {
		t.Errorf("big=%d skipped=%d", s.hit("/docs/big"), src.Result.Skipped)
	}
	a := got[base+"/docs/a"]
	if a.Name != "Page A" || a.Status != "ready" || a.SourceID != src.ID {
		t.Fatalf("page A: %+v", a)
	}
	text := e.text(t, a)
	if !strings.Contains(text, "Delivery takes two days.") || strings.Contains(text, "NAVTEXT") || strings.Contains(text, "FOOTERTEXT") {
		t.Fatalf("page A text: %q", text)
	}
	var meta map[string]any
	var mj, ref, hash string
	e.db.R.QueryRow(`SELECT metadata_json, source_ref, source_hash FROM documents WHERE id = ?`, a.ID).Scan(&mj, &ref, &hash)
	json.Unmarshal([]byte(mj), &meta)
	if meta["source"] != "web" || meta["url"] != base+"/docs/a" || meta["title"] != "Page A" || ref != base+"/docs/a" || hash == "" {
		t.Fatalf("metadata %v ref %s hash %s", meta, ref, hash)
	}
	notes := got[base+"/docs/notes"]
	if notes.Name != "Notes" || !strings.Contains(e.text(t, notes), "Plain text notes") {
		t.Fatalf("plain text page: %+v", notes)
	}
	if src.Pages != 6 || src.Result.Added != 6 {
		t.Fatalf("source counts: pages %d, result %+v", src.Pages, src.Result)
	}
	// searchable like any document
	res, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib}, Query{Text: "delivery days"})
	if err != nil || len(res.Hits) == 0 || res.Hits[0].DocumentID != a.ID {
		t.Fatalf("search: %+v %v", res, err)
	}

	// Metadata set by people survives a sync.
	e.db.W.Exec(`UPDATE documents SET metadata_json = json_set(metadata_json, '$.team', 'support') WHERE id = ?`, a.ID)

	// Re-sync: nothing changed, nothing reindexed.
	gens := map[string]int64{}
	for _, d := range docs {
		gens[d.ID] = d.generation
	}
	src = e.sync(t, lib, src.ID)
	if src.Result.Unchanged != 6 || src.Result.Added+src.Result.Updated+src.Result.Removed != 0 {
		t.Fatalf("unchanged resync: %+v", src.Result)
	}
	docs, _ = e.s.ListDocuments(ctx, e.orbit, lib, "viewer")
	for _, d := range docs {
		if d.generation != gens[d.ID] {
			t.Errorf("%s was reindexed", d.Name)
		}
	}

	// Page B changes, page A disappears.
	s.set("/docs/b", page("Page B v2", `<h1>Page B</h1><p>Returns within 30 days now.</p>`))
	s.set("/docs/a", "")
	s.mu.Lock()
	delete(s.body, "/docs/a")
	s.mu.Unlock()
	src = e.sync(t, lib, src.ID)
	// deep1 was only reachable through A, so it goes too
	if src.Result.Updated != 1 || src.Result.Removed != 2 || src.Pages != 4 {
		t.Fatalf("changed resync: %+v, pages %d", src.Result, src.Pages)
	}
	docs, _ = e.s.ListDocuments(ctx, e.orbit, lib, "viewer")
	got = byURL(docs)
	b := got[base+"/docs/b"]
	if _, ok := got[base+"/docs/a"]; ok || b.Name != "Page B v2" || b.Status != "ready" || !strings.Contains(e.text(t, b), "30 days") {
		t.Fatalf("after change: %v, b=%+v", sortedKeys(got), b)
	}
	res, _ = e.s.Search(ctx, e.orbit, "viewer", []string{lib}, Query{Text: "returns 30 days"})
	if len(res.Hits) == 0 || !strings.Contains(res.Hits[0].Content, "30 days") {
		t.Fatalf("search after change: %+v", res.Hits)
	}
	// A's document went, with the metadata people gave it.
	var count int
	e.db.R.QueryRow(`SELECT COUNT(*) FROM documents WHERE metadata_json LIKE '%support%'`).Scan(&count)
	if count != 0 {
		t.Fatal("a removed page kept its document")
	}

	// Deleting the source deletes its documents and their files.
	file := fileKey(b.sha)
	n, err := e.s.DeleteSource(ctx, e.orbit, lib, src.ID, "editor")
	if err != nil || n != 4 {
		t.Fatalf("delete: %d %v", n, err)
	}
	docs, _ = e.s.ListDocuments(ctx, e.orbit, lib, "viewer")
	if len(docs) != 0 {
		t.Fatalf("%d documents left", len(docs))
	}
	if _, err := e.s.blobs.Stat(ctx, file); !errors.Is(err, blob.ErrNotFound) {
		t.Fatal("file of a removed document kept")
	}
	if _, err := e.s.DeleteSource(ctx, e.orbit, lib, src.ID, "editor"); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestWebSourceKeepsUserMetadata(t *testing.T) {
	e := setupSources(t, true, "")
	s := newSite(t)
	lib := e.library(t)
	src := e.addWeb(t, lib, map[string]any{"url": s.srv.URL + "/docs/b", "max_depth": 0})
	docs, _ := e.s.ListDocuments(context.Background(), e.orbit, lib, "viewer")
	if len(docs) != 1 {
		t.Fatalf("%d documents", len(docs))
	}
	setTeam := `UPDATE documents SET metadata_json = json_set(metadata_json, '$.team', 'support') WHERE id = ?`
	if e.db.PG() {
		setTeam = `UPDATE documents SET metadata_json = (mercury_json(metadata_json) || '{"team":"support"}'::jsonb)::text WHERE id = ?`
	}
	e.db.W.Exec(setTeam, docs[0].ID)
	s.set("/docs/b", page("Page B v2", `<p>new text</p>`))
	src = e.sync(t, lib, src.ID)
	var mj string
	e.db.R.QueryRow(`SELECT metadata_json FROM documents WHERE id = ?`, docs[0].ID).Scan(&mj)
	var meta map[string]any
	json.Unmarshal([]byte(mj), &meta)
	if src.Result.Updated != 1 || meta["team"] != "support" || meta["title"] != "Page B v2" {
		t.Fatalf("result %+v, metadata %v", src.Result, meta)
	}
}

func TestWebSourceLimitsAndFilters(t *testing.T) {
	e := setupSources(t, true, "")
	s := newSite(t)
	ctx := context.Background()
	names := func(lib string) []string {
		docs, _ := e.s.ListDocuments(ctx, e.orbit, lib, "viewer")
		var out []string
		for _, d := range docs {
			out = append(out, strings.TrimPrefix(d.SourceURL, s.srv.URL))
		}
		sort.Strings(out)
		return out
	}
	cases := []struct {
		name string
		cfg  map[string]any
		want string
	}{
		{"max pages", map[string]any{"max_pages": 2, "use_sitemap": false}, "/docs/ /docs/a"},
		{"depth 0", map[string]any{"max_depth": 0}, "/docs/"},
		{"no sitemap", map[string]any{"use_sitemap": false, "max_depth": 1}, "/docs/ /docs/a /docs/b /docs/notes"},
		{"exclude", map[string]any{"exclude": []string{"/docs/b*", "*notes"}, "max_depth": 1}, "/docs/ /docs/a /docs/from-sitemap"},
		{"include", map[string]any{"include": []string{"/docs/a"}, "max_depth": 1}, "/docs/a"},
		{"other paths", map[string]any{"same_path": false, "max_depth": 1, "use_sitemap": false}, "/blog/post /docs/ /docs/a /docs/b /docs/notes"},
	}
	for _, c := range cases {
		lib := e.library(t)
		c.cfg["url"] = s.srv.URL + "/docs/"
		src := e.addWeb(t, lib, c.cfg)
		if got := strings.Join(names(lib), " "); got != c.want || src.Status != "idle" {
			t.Errorf("%s: got %q (%s %s), want %q", c.name, got, src.Status, src.Error, c.want)
		}
	}
}

func TestWebSourceErrors(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()

	// Without the instance flag, private addresses are refused at connect time.
	e := setupSources(t, false, "")
	lib := e.library(t)
	src := e.addWeb(t, lib, map[string]any{"url": s.srv.URL + "/docs/"})
	if src.Status != "error" || !strings.HasPrefix(src.Error, "egress_blocked") || s.hit("/docs/") != 0 {
		t.Fatalf("private site: %s %q, hits %d", src.Status, src.Error, s.hit("/docs/"))
	}
	_, err := e.s.PreviewSource(ctx, e.orbit, lib, "editor", SourceInput{Kind: "web", Config: json.RawMessage(`{"url":"` + s.srv.URL + `/docs/"}`)})
	var se *SourceError
	if !errors.As(err, &se) || se.Code != "egress_blocked" || !strings.Contains(se.Message, "always blocked") {
		t.Fatalf("private preview: %v", err)
	}

	e = setupSources(t, true, "")
	lib = e.library(t)
	// robots.txt forbids the start page
	src = e.addWeb(t, lib, map[string]any{"url": s.srv.URL + "/docs/private/secret"})
	if !strings.HasPrefix(src.Error, "robots_disallowed") || s.hit("/docs/private/secret") != 0 {
		t.Fatalf("robots: %q", src.Error)
	}
	// a missing start page fails the sync and removes nothing
	src = e.addWeb(t, lib, map[string]any{"url": s.srv.URL + "/docs/b", "max_depth": 0})
	if src.Pages != 1 {
		t.Fatalf("first sync: %+v", src)
	}
	s.mu.Lock()
	delete(s.body, "/docs/b")
	s.mu.Unlock()
	src = e.sync(t, lib, src.ID)
	if src.Status != "error" || !strings.HasPrefix(src.Error, "fetch_failed") || src.Pages != 1 {
		t.Fatalf("missing start page: %s %q %d", src.Status, src.Error, src.Pages)
	}
	// viewers cannot add or sync
	if _, err := e.s.CreateSource(ctx, e.orbit, lib, "viewer", SourceInput{Kind: "web", Config: json.RawMessage(`{"url":"https://x.com"}`)}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer create: %v", err)
	}
	if _, err := e.s.SyncSource(ctx, e.orbit, lib, src.ID, "viewer"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer sync: %v", err)
	}
}

func TestWebPreview(t *testing.T) {
	e := setupSources(t, true, "")
	s := newSite(t)
	lib := e.library(t)
	p, err := e.s.PreviewSource(context.Background(), e.orbit, lib, "editor",
		SourceInput{Kind: "web", Config: json.RawMessage(`{"url":"` + s.srv.URL + `/docs/"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != "Docs home" || len(p.URLs) < 4 || p.URLs[0] != s.srv.URL+"/docs/" || p.URLs[1] != s.srv.URL+"/docs/from-sitemap" {
		t.Fatalf("preview: %+v", p)
	}
	for _, u := range p.URLs {
		if strings.Contains(u, "private") || strings.Contains(u, "blog") || strings.Contains(u, "utm_") || strings.Contains(u, "#") {
			t.Errorf("preview lists %s", u)
		}
	}
	if s.hit("/docs/a") != 0 {
		t.Fatal("preview crawled linked pages")
	}
	var n int
	e.db.R.QueryRow(`SELECT COUNT(*) FROM library_sources`).Scan(&n)
	if n != 0 {
		t.Fatal("preview stored a source")
	}
}

func TestSourceScheduleClaimsOnce(t *testing.T) {
	e := setupSources(t, true, "")
	s := newSite(t)
	ctx := context.Background()
	lib := e.library(t)
	daily := "daily"
	raw := json.RawMessage(`{"url":"` + s.srv.URL + `/docs/b","max_depth":0}`)
	src, err := e.s.CreateSource(ctx, e.orbit, lib, "editor", SourceInput{Kind: "web", Config: raw, Schedule: &daily})
	if err != nil {
		t.Fatal(err)
	}
	src = e.waitSource(t, lib, src.ID)
	if src.NextSyncAt == nil || src.NextSyncAt.Sub(e.now.Now()) < 23*time.Hour {
		t.Fatalf("next sync: %v", src.NextSyncAt)
	}
	jobsOf := func() int {
		var n int
		e.db.R.QueryRow(`SELECT COUNT(*) FROM jobs WHERE kind = ?`, JobSourceSync).Scan(&n)
		return n
	}
	before := jobsOf()
	e.RunDueSourcesTwice(t) // not due yet
	if jobsOf() != before {
		t.Fatal("a schedule fired early")
	}
	e.now.add(25 * time.Hour)
	e.RunDueSourcesTwice(t)
	if jobsOf() != before+1 {
		t.Fatalf("jobs %d, want %d", jobsOf(), before+1)
	}
	src = e.waitSource(t, lib, src.ID)
	if s.hit("/docs/b") != 2 || src.NextSyncAt.Sub(e.now.Now()) < 23*time.Hour {
		t.Fatalf("after scheduled sync: hits %d next %v", s.hit("/docs/b"), src.NextSyncAt)
	}

	// Turning the schedule off clears the next run; a running sync blocks another.
	off := "off"
	src, err = e.s.UpdateSource(ctx, e.orbit, lib, src.ID, "editor", SourceInput{Schedule: &off})
	if err != nil || src.NextSyncAt != nil {
		t.Fatalf("schedule off: %v %v", src.NextSyncAt, err)
	}
	e.db.W.Exec(`UPDATE library_sources SET status = 'syncing', updated_at = ? WHERE id = ?`, e.now.Now().UnixMilli(), src.ID)
	var se *SourceError
	if _, err := e.s.SyncSource(ctx, e.orbit, lib, src.ID, "editor"); !errors.As(err, &se) || se.Code != "source_busy" {
		t.Fatalf("second sync: %v", err)
	}
	// ... unless it has made no progress for half an hour
	e.now.add(31 * time.Minute)
	if _, err := e.s.SyncSource(ctx, e.orbit, lib, src.ID, "editor"); err != nil {
		t.Fatalf("stale sync: %v", err)
	}
	e.waitSource(t, lib, src.ID)
}

// RunDueSourcesTwice runs the schedule check from two "replicas" at once.
func (e *srcEnv) RunDueSourcesTwice(t *testing.T) {
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); e.s.RunDueSources(context.Background()) }()
	}
	wg.Wait()
}

func TestDeleteLibraryRemovesSources(t *testing.T) {
	e := setupSources(t, true, "")
	s := newSite(t)
	ctx := context.Background()
	lib := e.library(t)
	e.addWeb(t, lib, map[string]any{"url": s.srv.URL + "/docs/b", "max_depth": 0})
	if err := e.s.DeleteLibrary(ctx, e.orbit, lib, "owner"); err != nil {
		t.Fatal(err)
	}
	var n int
	e.db.R.QueryRow(`SELECT (SELECT COUNT(*) FROM library_sources) + (SELECT COUNT(*) FROM documents)`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d rows left", n)
	}
}

// A source left syncing with no sync job (the job failed for good during a
// shutdown) is marked interrupted instead of syncing forever.
func TestRecoverStuckSource(t *testing.T) {
	s := newSite(t)
	e := setupSources(t, true, "")
	lib := e.library(t)
	src := e.addWeb(t, lib, map[string]any{"url": s.srv.URL + "/docs/b", "max_depth": 0})
	e.waitNoLiveJobs(t)
	if _, err := e.db.W.Exec(`UPDATE library_sources SET status = 'syncing', updated_at = ? WHERE id = ?`, e.now.Now().UnixMilli(), src.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.RecoverStuck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.s.source(context.Background(), e.orbit, lib, src.ID); got.Status != "syncing" {
		t.Fatalf("a sync that just started was touched: %s", got.Status)
	}
	e.now.add(5 * time.Minute)
	if _, err := e.s.RecoverStuck(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := e.s.source(context.Background(), e.orbit, lib, src.ID)
	if got.Status != "error" || !strings.HasPrefix(got.Error, "interrupted") {
		t.Fatalf("stuck source: %s %q", got.Status, got.Error)
	}
}

// waitNoLiveJobs waits until no job is queued or running. A source turns idle
// a moment before its sync job is marked done, and a live job rightly keeps
// the source from being recovered or taken over.
func (e *srcEnv) waitNoLiveJobs(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var live int
		if err := e.db.R.QueryRow(`SELECT COUNT(*) FROM jobs WHERE status IN ('queued', 'running')`).Scan(&live); err != nil {
			t.Fatal(err)
		}
		if live == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d jobs still live", live)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (e *srcEnv) updatedAt(t *testing.T, id string) int64 {
	t.Helper()
	var at int64
	if err := e.db.R.QueryRow(`SELECT updated_at FROM library_sources WHERE id = ?`, id).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

// A sync that only skips or fails pages (or waits on Notion) still counts as
// alive: the heartbeat is throttled but never lets updated_at go stale.
func TestSyncHeartbeat(t *testing.T) {
	s := newSite(t)
	e := setupSources(t, true, "")
	ctx := context.Background()
	lib := e.library(t)
	src := e.addWeb(t, lib, map[string]any{"url": s.srv.URL + "/docs/b", "max_depth": 0})
	e.waitNoLiveJobs(t)
	if _, err := e.db.W.Exec(`UPDATE library_sources SET status = 'syncing', updated_at = ? WHERE id = ?`, e.now.Now().UnixMilli(), src.ID); err != nil {
		t.Fatal(err)
	}
	run, err := e.s.newRun(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	start := e.updatedAt(t, src.ID)
	e.now.add(10 * time.Second)
	if err := run.heartbeat(ctx); err != nil || e.updatedAt(t, src.ID) != start {
		t.Fatalf("heartbeat inside the throttle window wrote: %v", err)
	}
	e.now.add(25 * time.Minute)
	if err := run.heartbeat(ctx); err != nil {
		t.Fatal(err)
	}
	beat := e.updatedAt(t, src.ID)
	if beat != e.now.Now().UnixMilli() {
		t.Fatalf("heartbeat did not write: %d", beat)
	}
	// a second sync cannot take over 25 minutes + 25 minutes after the last beat
	e.now.add(25 * time.Minute)
	if started, _ := e.s.startSync(ctx, src.ID); started {
		t.Fatal("a second sync started over a live one")
	}
	// a deleted source stops the sync
	e.db.W.Exec(`UPDATE library_sources SET status = 'idle' WHERE id = ?`, src.ID)
	e.now.add(time.Minute)
	if err := run.heartbeat(ctx); !errors.Is(err, errSourceGone) {
		t.Fatalf("heartbeat on a finished source: %v", err)
	}
}

// The crawler beats on every URL it handles, not only on saved pages.
func TestCrawlBeatsOnEveryURL(t *testing.T) {
	s := newSite(t)
	cfg := WebConfig{URL: s.srv.URL + "/docs/", MaxDepth: 2, MaxPages: 20, UseSitemap: true}
	c, err := newCrawler(cfg, http.DefaultClient, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	sink := &beatSink{}
	if err := c.crawl(context.Background(), sink); err != nil {
		t.Fatal(err)
	}
	if handled := sink.pages + sink.skips + sink.fails; sink.beats < handled || sink.skips+sink.fails == 0 {
		t.Fatalf("beats %d for %d pages, %d skipped, %d failed", sink.beats, sink.pages, sink.skips, sink.fails)
	}
}

type beatSink struct{ beats, pages, skips, fails int }

func (b *beatSink) page(context.Context, fetchedPage) error { b.pages++; return nil }
func (b *beatSink) failed(string)                           { b.fails++ }
func (b *beatSink) skipped()                                { b.skips++ }
func (b *beatSink) heartbeat(context.Context) error         { b.beats++; return nil }

// docGate allows at most max documents in the orbit and max bytes of upload each.
func (e *srcEnv) docGate(max int64) Gate {
	return func(ctx context.Context, orbitID, limit string, add int64) error {
		if limit != billing.LimitDocuments {
			return nil
		}
		var n int64
		e.db.R.QueryRow(`SELECT COUNT(*) FROM documents WHERE orbit_id = ?`, orbitID).Scan(&n)
		if n+add > max {
			return &billing.LimitError{Limit: limit, Used: float64(n), Max: float64(max), Plan: "Free"}
		}
		return nil
	}
}

func TestSourceSyncStopsAtDocumentLimit(t *testing.T) {
	e := setupSources(t, true, "")
	s := newSite(t)
	ctx := context.Background()
	lib := e.library(t)
	e.s.SetGate(e.docGate(2))
	src := e.addWeb(t, lib, map[string]any{"url": s.srv.URL + "/docs/"})
	if src.Status != "error" || !strings.HasPrefix(src.Error, "plan_limit:") {
		t.Fatalf("sync: %s %q", src.Status, src.Error)
	}
	docs, _ := e.s.ListDocuments(ctx, e.orbit, lib, "viewer")
	if len(docs) != 2 {
		t.Fatalf("documents added past the limit: %d", len(docs))
	}
	// At the limit, a new sync is refused before it starts.
	_, err := e.s.SyncSource(ctx, e.orbit, lib, src.ID, "editor")
	var le *billing.LimitError
	if !errors.As(err, &le) {
		t.Fatalf("sync at the limit: %v", err)
	}
	got, _ := e.s.source(ctx, e.orbit, lib, src.ID)
	if got.Status != "error" || !strings.HasPrefix(got.Error, "plan_limit:") {
		t.Fatalf("source after refused sync: %s %q", got.Status, got.Error)
	}
}

func TestUploadChecksRealSizeAfterSpooling(t *testing.T) {
	e := setupSources(t, true, "")
	lib := e.library(t)
	e.s.SetGate(func(ctx context.Context, orbitID, limit string, add int64) error {
		if limit == billing.LimitStorage && add > 10 {
			return &billing.LimitError{Limit: limit, Used: 0, Max: 1, Plan: "Free"}
		}
		return nil
	})
	_, err := e.s.Upload(context.Background(), e.orbit, lib, "editor", "big.txt", strings.NewReader(strings.Repeat("x", 50)))
	var le *billing.LimitError
	if !errors.As(err, &le) {
		t.Fatalf("upload over the limit: %v", err)
	}
	var n int
	e.db.R.QueryRow(`SELECT COUNT(*) FROM documents`).Scan(&n)
	if n != 0 {
		t.Fatalf("document created: %d", n)
	}
	if _, err := e.s.Upload(context.Background(), e.orbit, lib, "editor", "ok.txt", strings.NewReader("small")); err != nil {
		t.Fatal(err)
	}
}
