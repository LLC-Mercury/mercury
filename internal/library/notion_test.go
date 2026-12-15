package library

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

const (
	testNotionToken = "secret_abcdefghijklmnopqrstuvwxyz0123"
	pHandbook       = "11111111-1111-1111-1111-111111111111"
	pChild          = "22222222-2222-2222-2222-222222222222"
	dbTasks         = "33333333-3333-3333-3333-333333333333"
	pRow            = "44444444-4444-4444-4444-444444444444"
	pOrphan         = "55555555-5555-5555-5555-555555555555"
	bColumn         = "66666666-6666-6666-6666-666666666666"
	pInColumn       = "77777777-7777-7777-7777-777777777777"
)

type obj = map[string]any

func rt(parts ...string) []obj {
	var out []obj
	for _, p := range parts {
		out = append(out, obj{"type": "text", "plain_text": p})
	}
	return out
}

func notionPage(id, title string, parent obj, edited string) obj {
	return obj{"object": "page", "id": id, "url": "https://www.notion.so/" + strings.ReplaceAll(id, "-", ""),
		"last_edited_time": edited, "archived": false, "parent": parent,
		"properties": obj{"Name": obj{"id": "title", "type": "title", "title": rt(title)}}}
}

func blk(id, typ string, body obj, children bool) obj {
	return obj{"object": "block", "id": id, "type": typ, "has_children": children, typ: body}
}

type fakeNotion struct {
	srv     *httptest.Server
	mu      sync.Mutex
	hits    map[string]int
	objects map[string]obj   // pages and databases by id
	order   []string         // search order
	blocks  map[string][]obj // children by block id
	rows    map[string][]string
	limited int    // answer 429 to this many search calls first
	refuse  string // when set, every page read answers 400 with this message
}

func (f *fakeNotion) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for k, v := range f.hits {
		if strings.HasPrefix(k, prefix) {
			n += v
		}
	}
	return n
}

// paged answers two results at a time.
func paged(w http.ResponseWriter, all []obj, cursor string) {
	start, _ := strconv.Atoi(cursor)
	end := min(start+2, len(all))
	res := obj{"object": "list", "results": all[start:end], "has_more": end < len(all), "next_cursor": nil}
	if end < len(all) {
		res["next_cursor"] = strconv.Itoa(end)
	}
	json.NewEncoder(w).Encode(res)
}

func newFakeNotion(t *testing.T) *fakeNotion {
	f := &fakeNotion{hits: map[string]int{}, objects: map[string]obj{}, blocks: map[string][]obj{}, rows: map[string][]string{}}
	ws := obj{"type": "workspace", "workspace": true}
	add := func(o obj) {
		f.objects[o["id"].(string)] = o
		f.order = append(f.order, o["id"].(string))
	}
	add(notionPage(pHandbook, "Handbook", ws, "2026-01-01T00:00:00.000Z"))
	add(notionPage(pChild, "Child page", obj{"type": "page_id", "page_id": pHandbook}, "2026-01-01T00:00:00.000Z"))
	add(obj{"object": "database", "id": dbTasks, "title": rt("Tasks"), "last_edited_time": "2026-01-01T00:00:00.000Z",
		"parent": obj{"type": "page_id", "page_id": pHandbook}, "properties": obj{"Name": obj{"id": "title", "type": "title", "title": obj{}}}})
	row := notionPage(pRow, "Write docs", obj{"type": "database_id", "database_id": dbTasks}, "2026-01-01T00:00:00.000Z")
	row["properties"].(obj)["Status"] = obj{"type": "select", "select": obj{"name": "Active"}}
	row["properties"].(obj)["Tags"] = obj{"type": "multi_select", "multi_select": []obj{{"name": "docs"}, {"name": "q1"}}}
	add(row)
	add(notionPage(pOrphan, "Orphan", ws, "2026-01-01T00:00:00.000Z"))
	add(notionPage(pInColumn, "In a column", obj{"type": "block_id", "block_id": bColumn}, "2026-01-01T00:00:00.000Z"))
	f.rows[dbTasks] = []string{pRow}

	f.blocks[pHandbook] = []obj{
		blk("b1", "heading_1", obj{"rich_text": rt("Handbook intro")}, false),
		blk("b2", "paragraph", obj{"rich_text": rt("Welcome ", "team")}, false),
		blk("b3", "bulleted_list_item", obj{"rich_text": rt("Point one")}, true),
		blk("b4", "numbered_list_item", obj{"rich_text": rt("First")}, false),
		blk("b5", "numbered_list_item", obj{"rich_text": rt("Second")}, false),
		blk("b6", "to_do", obj{"rich_text": rt("Done task"), "checked": true}, false),
		blk("b7", "quote", obj{"rich_text": rt("A quote")}, false),
		blk("b8", "code", obj{"rich_text": rt("fmt.Println(1)"), "language": "go"}, false),
		blk("b9", "callout", obj{"rich_text": rt("Mind this"), "icon": obj{"type": "emoji", "emoji": "💡"}}, false),
		blk("b10", "toggle", obj{"rich_text": rt("More")}, true),
		blk("b11", "table", obj{"table_width": 2, "has_column_header": true}, true),
		blk("b12", "child_page", obj{"title": "Child page"}, true),
		blk("b13", "child_database", obj{"title": "Tasks"}, true),
		blk("b14", "column_list", obj{}, true),
		blk("b15", "unsupported", obj{}, false),
	}
	f.blocks["b3"] = []obj{blk("b3a", "bulleted_list_item", obj{"rich_text": rt("Sub point")}, false)}
	f.blocks["b10"] = []obj{blk("b10a", "paragraph", obj{"rich_text": rt("Hidden detail")}, false)}
	f.blocks["b11"] = []obj{
		blk("r1", "table_row", obj{"cells": [][]obj{rt("Name"), rt("Role")}}, false),
		blk("r2", "table_row", obj{"cells": [][]obj{rt("Ann"), rt("Lead")}}, false),
	}
	f.blocks["b14"] = []obj{blk(bColumn, "column", obj{}, true)}
	f.blocks[bColumn] = []obj{blk("c1", "paragraph", obj{"rich_text": rt("Left column text")}, false), blk("c2", "child_page", obj{"title": "In a column"}, true)}
	f.blocks[pChild] = []obj{blk("p2a", "paragraph", obj{"rich_text": rt("Child content")}, false)}
	f.blocks[pRow] = []obj{blk("rowa", "paragraph", obj{"rich_text": rt("Row body")}, false)}
	f.blocks[pOrphan] = []obj{blk("o1", "paragraph", obj{"rich_text": rt("Orphan text")}, false)}
	f.blocks[pInColumn] = []obj{blk("ic1", "paragraph", obj{"rich_text": rt("Column page text")}, false)}

	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.hits[r.Method+" "+r.URL.Path]++
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Notion-Version") != notionVersion {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(obj{"object": "error", "code": "missing_version", "message": "Notion-Version header failed validation"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+testNotionToken {
			w.WriteHeader(401)
			json.NewEncoder(w).Encode(obj{"object": "error", "code": "unauthorized", "message": "API token is invalid."})
			return
		}
		notFound := func() {
			w.WriteHeader(404)
			json.NewEncoder(w).Encode(obj{"object": "error", "code": "object_not_found", "message": "Could not find object"})
		}
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		var body struct {
			StartCursor string `json:"start_cursor"`
			PageSize    int    `json:"page_size"`
			Filter      *struct {
				Value string `json:"value"`
			} `json:"filter"`
		}
		if r.Body != nil {
			json.NewDecoder(r.Body).Decode(&body)
		}
		switch {
		case r.URL.Path == "/v1/users/me":
			json.NewEncoder(w).Encode(obj{"object": "user", "type": "bot", "name": "Mercury", "bot": obj{"workspace_name": "Acme"}})
		case r.URL.Path == "/v1/search" && r.Method == "POST":
			if f.limited > 0 {
				f.limited--
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(429)
				json.NewEncoder(w).Encode(obj{"object": "error", "code": "rate_limited"})
				return
			}
			var all []obj
			for _, id := range f.order {
				if o, ok := f.objects[id]; ok && (body.Filter == nil || o["object"] == body.Filter.Value) {
					all = append(all, o)
				}
			}
			paged(w, all, body.StartCursor)
		case len(parts) == 3 && parts[1] == "pages" && f.refuse != "":
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(obj{"object": "error", "code": "validation_error", "message": f.refuse})
		case len(parts) == 3 && parts[1] == "pages":
			o, ok := f.objects[parts[2]]
			if !ok || o["object"] != "page" {
				notFound()
				return
			}
			json.NewEncoder(w).Encode(o)
		case len(parts) == 3 && parts[1] == "databases":
			o, ok := f.objects[parts[2]]
			if !ok || o["object"] != "database" {
				notFound()
				return
			}
			json.NewEncoder(w).Encode(o)
		case len(parts) == 4 && parts[1] == "databases" && parts[3] == "query":
			var all []obj
			for _, id := range f.rows[parts[2]] {
				if o, ok := f.objects[id]; ok {
					all = append(all, o)
				}
			}
			paged(w, all, body.StartCursor)
		case len(parts) == 3 && parts[1] == "blocks" && parts[2] == bColumn:
			json.NewEncoder(w).Encode(obj{"object": "block", "id": bColumn, "type": "column", "parent": obj{"type": "block_id", "block_id": "b14"}})
		case len(parts) == 3 && parts[1] == "blocks" && parts[2] == "b14":
			json.NewEncoder(w).Encode(obj{"object": "block", "id": "b14", "type": "column_list", "parent": obj{"type": "page_id", "page_id": pHandbook}})
		case len(parts) == 4 && parts[1] == "blocks" && parts[3] == "children":
			list, ok := f.blocks[parts[2]]
			if !ok {
				notFound()
				return
			}
			paged(w, list, r.URL.Query().Get("start_cursor"))
		default:
			notFound()
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (e *srcEnv) addNotion(t *testing.T, lib string, cfg string) *Source {
	t.Helper()
	tok := testNotionToken
	src, err := e.s.CreateSource(context.Background(), e.orbit, lib, "editor", SourceInput{Kind: "notion", Token: &tok, Config: json.RawMessage(cfg)})
	if err != nil {
		t.Fatal(err)
	}
	return e.waitSource(t, lib, src.ID)
}

func docsByRef(t *testing.T, e *srcEnv, lib string) map[string]Document {
	docs, err := e.s.ListDocuments(context.Background(), e.orbit, lib, "viewer")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Document{}
	for _, d := range docs {
		var ref string
		e.db.R.QueryRow(`SELECT source_ref FROM documents WHERE id = ?`, d.ID).Scan(&ref)
		out[ref] = d
	}
	return out
}

func refs(m map[string]Document) string {
	var out []string
	for k := range m {
		out = append(out, k[:1])
	}
	sort.Strings(out)
	return strings.Join(out, "")
}

func TestNotionSource(t *testing.T) {
	f := newFakeNotion(t)
	f.limited = 1
	e := setupSources(t, true, f.srv.URL)
	ctx := context.Background()
	lib := e.library(t)
	src := e.addNotion(t, lib, `{}`)
	if src.Status != "idle" || src.Name != "Acme" {
		t.Fatalf("sync: %s %q name %q", src.Status, src.Error, src.Name)
	}
	if f.count("POST /v1/search") != 4 { // one 429, then three pages of two
		t.Fatalf("search calls: %d", f.count("POST /v1/search"))
	}
	got := docsByRef(t, e, lib)
	if refs(got) != "12457" {
		t.Fatalf("pages: %v", refs(got))
	}
	hb := got[pHandbook]
	if hb.Name != "Handbook" || hb.Status != "ready" || hb.SourceURL != "https://www.notion.so/"+strings.ReplaceAll(pHandbook, "-", "") {
		t.Fatalf("handbook: %+v", hb)
	}
	text := e.text(t, hb)
	for _, want := range []string{"# Handbook\n", "# Handbook intro", "Welcome team", "- Point one\n  - Sub point", "1. First\n2. Second",
		"- [x] Done task", "> A quote", "```go\nfmt.Println(1)\n```", "> 💡 Mind this", "- More\n  Hidden detail",
		"| Name | Role |\n| --- | --- |\n| Ann | Lead |", "→ Child page", "Left column text"} {
		if !strings.Contains(text, want) {
			t.Errorf("handbook misses %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Child content") {
		t.Error("a child page was inlined")
	}
	row := e.text(t, got[pRow])
	if !strings.Contains(row, "Status: Active") || !strings.Contains(row, "Tags: docs, q1") || !strings.Contains(row, "Row body") {
		t.Fatalf("database row: %q", row)
	}
	var mj string
	e.db.R.QueryRow(`SELECT metadata_json FROM documents WHERE id = ?`, hb.ID).Scan(&mj)
	var meta map[string]any
	json.Unmarshal([]byte(mj), &meta)
	if meta["source"] != "notion" || meta["title"] != "Handbook" || meta["edited_at"] != "2026-01-01T00:00:00.000Z" || meta["url"] != hb.SourceURL {
		t.Fatalf("metadata: %v", meta)
	}

	// The token is sealed and never returned.
	var sealed []byte
	e.db.R.QueryRow(`SELECT secret_sealed FROM library_sources WHERE id = ?`, src.ID).Scan(&sealed)
	if len(sealed) == 0 || bytes.Contains(sealed, []byte(testNotionToken)) {
		t.Fatal("token stored in the clear")
	}
	out, _ := json.Marshal(src)
	list, _ := e.s.ListSources(ctx, e.orbit, lib, "viewer")
	out2, _ := json.Marshal(list)
	if bytes.Contains(out, []byte(testNotionToken)) || bytes.Contains(out2, []byte(testNotionToken)) || !src.HasToken {
		t.Fatal("token returned")
	}
	var dek []byte
	e.db.R.QueryRow(`SELECT wrapped_dek FROM secrets_keys WHERE orbit_id = 'o1'`).Scan(&dek)
	if _, err := e.keys.Decrypt(dek, sealed, sourceAD("another")); err == nil {
		t.Fatal("token opens under another source")
	}

	// Nothing edited: no page is fetched again.
	blocksBefore := f.count("GET /v1/blocks/")
	src = e.sync(t, lib, src.ID)
	if src.Result.Unchanged != 5 || src.Result.Added+src.Result.Updated+src.Result.Removed != 0 || f.count("GET /v1/blocks/") != blocksBefore {
		t.Fatalf("unchanged resync: %+v, block calls %d -> %d", src.Result, blocksBefore, f.count("GET /v1/blocks/"))
	}

	// One page edited, one unshared.
	f.mu.Lock()
	f.objects[pChild]["last_edited_time"] = "2026-02-01T00:00:00.000Z"
	f.blocks[pChild] = []obj{blk("p2a", "paragraph", obj{"rich_text": rt("Child content, edited")}, false)}
	delete(f.objects, pOrphan)
	childCalls := f.hits["GET /v1/blocks/"+pChild+"/children"]
	f.mu.Unlock()
	blocksBefore = f.count("GET /v1/blocks/")
	src = e.sync(t, lib, src.ID)
	if src.Result.Updated != 1 || src.Result.Removed != 1 || src.Result.Unchanged != 3 || src.Pages != 4 {
		t.Fatalf("changed resync: %+v pages %d", src.Result, src.Pages)
	}
	if f.count("GET /v1/blocks/") != blocksBefore+1 || f.count("GET /v1/blocks/"+pChild+"/children") != childCalls+1 {
		t.Fatalf("only the edited page should be fetched: %d -> %d", blocksBefore, f.count("GET /v1/blocks/"))
	}
	got = docsByRef(t, e, lib)
	if _, ok := got[pOrphan]; ok || !strings.Contains(e.text(t, got[pChild]), "edited") {
		t.Fatalf("after resync: %v", refs(got))
	}
}

func TestNotionRootPages(t *testing.T) {
	f := newFakeNotion(t)
	e := setupSources(t, true, f.srv.URL)
	lib := e.library(t)
	src := e.addNotion(t, lib, `{"root_pages":["https://www.notion.so/acme/Handbook-11111111111111111111111111111111?pvs=4"]}`)
	if src.Status != "idle" {
		t.Fatalf("sync: %s %s", src.Status, src.Error)
	}
	// everything under the handbook: its child, the database row and the page in a column
	if got := refs(docsByRef(t, e, lib)); got != "1247" {
		t.Fatalf("pages: %s", got)
	}
	var cfg NotionConfig
	json.Unmarshal(src.Config, &cfg)
	if len(cfg.RootPages) != 1 || cfg.RootPages[0] != pHandbook || cfg.Workspace != "Acme" {
		t.Fatalf("config: %+v", cfg)
	}
}

func TestNotionErrors(t *testing.T) {
	f := newFakeNotion(t)
	e := setupSources(t, true, f.srv.URL)
	ctx := context.Background()
	lib := e.library(t)
	var se *SourceError

	bad := "secret_wrongwrongwrongwrongwrongwrong"
	if _, err := e.s.CreateSource(ctx, e.orbit, lib, "editor", SourceInput{Kind: "notion", Token: &bad}); !errors.As(err, &se) || se.Code != "notion_unauthorized" {
		t.Fatalf("bad token: %v", err)
	}
	junk := "hello"
	if _, err := e.s.CreateSource(ctx, e.orbit, lib, "editor", SourceInput{Kind: "notion", Token: &junk}); err == nil || !strings.Contains(err.Error(), "secret_") {
		t.Fatalf("junk token: %v", err)
	}
	var n int
	e.db.R.QueryRow(`SELECT COUNT(*) FROM library_sources`).Scan(&n)
	if n != 0 {
		t.Fatal("a source with a bad token was stored")
	}

	// a root page that is not shared with the integration
	missing := `{"root_pages":["99999999999999999999999999999999"]}`
	src := e.addNotion(t, lib, missing)
	if src.Status != "error" || !strings.HasPrefix(src.Error, "notion_not_shared") || !strings.Contains(src.Error, "Connections") {
		t.Fatalf("unshared root: %s %q", src.Status, src.Error)
	}
	tok := testNotionToken
	if _, err := e.s.PreviewSource(ctx, e.orbit, lib, "editor", SourceInput{Kind: "notion", Token: &tok, Config: json.RawMessage(missing)}); !errors.As(err, &se) || se.Code != "notion_not_shared" {
		t.Fatalf("preview unshared: %v", err)
	}
	p, err := e.s.PreviewSource(ctx, e.orbit, lib, "editor", SourceInput{Kind: "notion", Token: &tok})
	if err != nil || p.Workspace != "Acme" || len(p.Pages) != 5 || p.Pages[0].Title != "Handbook" {
		t.Fatalf("preview: %+v %v", p, err)
	}

	// The token can be replaced, and a bad one is refused.
	if _, err := e.s.UpdateSource(ctx, e.orbit, lib, src.ID, "editor", SourceInput{Token: &bad}); !errors.As(err, &se) || se.Code != "notion_unauthorized" {
		t.Fatalf("bad token update: %v", err)
	}
	empty := `{"root_pages":[]}`
	if _, err := e.s.UpdateSource(ctx, e.orbit, lib, src.ID, "editor", SourceInput{Token: &tok, Config: json.RawMessage(empty)}); err != nil {
		t.Fatal(err)
	}
	if src = e.sync(t, lib, src.ID); src.Status != "idle" || src.Pages != 5 {
		t.Fatalf("after fixing: %s %s %d", src.Status, src.Error, src.Pages)
	}
}

// Long non-ASCII error text is cut on a character boundary, not mid-letter.
func TestErrorTextStaysUTF8(t *testing.T) {
	f := newFakeNotion(t)
	f.refuse = strings.Repeat("ошибка ", 100)
	e := setupSources(t, true, f.srv.URL)
	lib := e.library(t)
	// a root page search did not list is read directly, and refused
	src := e.addNotion(t, lib, `{"root_pages":["99999999999999999999999999999999"]}`)
	if src.Status != "error" || !strings.HasPrefix(src.Error, "notion_error") || !utf8.ValidString(src.Error) {
		t.Fatalf("source error %s %q", src.Status, src.Error)
	}

	d := e.upload(t, lib, "a.txt", returns)
	e.wait(t, lib)
	e.s.fail(context.Background(), d, &DocumentError{Code: "internal", Detail: strings.Repeat("ошибка ", 100)})
	var msg string
	if err := e.db.R.QueryRow(`SELECT error FROM documents WHERE id = ?`, d.ID).Scan(&msg); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(msg, "internal: ошибка") || !utf8.ValidString(msg) {
		t.Fatalf("document error %q", msg)
	}
}
