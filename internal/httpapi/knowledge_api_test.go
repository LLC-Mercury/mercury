package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mercury/internal/billing"
	"mercury/internal/egress"
	"mercury/internal/filescan"
	"mercury/internal/jobs"
	"mercury/internal/library"
)

// kbEnv is an orbit with a running library and one owner.
type kbEnv struct {
	*env
	owner  string
	orbit  string // /api/v1/orbits/{id}
	orbitI string
}

const kbSvc = "/api/v1/service/knowledge"

// newKB builds an env whose job queue runs, so uploaded documents get indexed.
func newKB(t *testing.T, more ...func(*Deps)) *kbEnv {
	t.Helper()
	dir := t.TempDir()
	e := newEnv(t, func(d *Deps) {
		d.MaxUpload = 1 << 20
		for _, m := range more {
			m(d)
		}
		q := jobs.NewQueue(d.DB, slog.New(slog.DiscardHandler))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { q.Run(ctx, 2); close(done) }()
		t.Cleanup(func() { cancel(); <-done })
		d.Library = library.New(d.DB, d.Identity, d.Studio, q, library.Options{FilesDir: filepath.Join(dir, "files"),
			MaxUpload: 1 << 20, Log: slog.New(slog.DiscardHandler)})
		d.Library.EnableSources(library.SourceOptions{Keys: testKeyring, Client: egress.NewClient(egress.Options{AllowPrivate: true})})
		if d.Billing != nil {
			d.Library.SetGate(d.Billing.Check) // as cmd/mercury wires it
		}
		if d.FileScan != nil {
			d.Library.SetFileGuard(FileGuard(d.FileScan, d.MaxUpload)) // as cmd/mercury wires it
		}
	})
	owner, orbit := e.signUp(t, "ann@example.com")
	return &kbEnv{env: e, owner: owner, orbit: orbit, orbitI: orbit[strings.LastIndex(orbit, "/")+1:]}
}

func (k *kbEnv) base(t *testing.T, name string) string {
	t.Helper()
	resp, b := k.do(t, "POST", k.orbit+"/libraries", k.owner, map[string]any{"name": name})
	if resp.StatusCode != 201 {
		t.Fatalf("create base: %d %v", resp.StatusCode, b)
	}
	return b["id"].(string)
}

func (k *kbEnv) key(t *testing.T, body map[string]any) (id, secret string) {
	t.Helper()
	resp, b := k.do(t, "POST", k.orbit+"/knowledge-keys", k.owner, body)
	if resp.StatusCode != 201 {
		t.Fatalf("create key: %d %v", resp.StatusCode, b)
	}
	return b["key"].(map[string]any)["id"].(string), b["secret"].(string)
}

// send calls the knowledge Service API with a JSON body.
func (k *kbEnv) send(t *testing.T, method, path, key string, body any, headers ...string) (*http.Response, map[string]any) {
	t.Helper()
	return k.do(t, method, kbSvc+path, key, body, headers...)
}

// sendFile calls it with a multipart file.
func (k *kbEnv) sendFile(t *testing.T, method, path, key, name, text string) (*http.Response, map[string]any) {
	t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	fw, _ := mw.CreateFormFile("file", name)
	fw.Write([]byte(text))
	mw.Close()
	req, _ := http.NewRequest(method, k.srv.URL+kbSvc+path, &b)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := k.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func (k *kbEnv) waitReady(t *testing.T, key, base, doc string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, d := k.send(t, "GET", "/bases/"+base+"/documents/"+doc, key, nil)
		if d["status"] == "ready" || d["status"] == "error" || time.Now().After(deadline) {
			if d["status"] != "ready" {
				t.Fatalf("document not ready: %v", d)
			}
			return d
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (k *kbEnv) keyRow(t *testing.T, id string) (calls int64, used *int64) {
	t.Helper()
	if err := k.db.R.QueryRow(`SELECT calls, last_used_at FROM knowledge_keys WHERE id = ?`, id).Scan(&calls, &used); err != nil {
		t.Fatal(err)
	}
	return calls, used
}

func TestKnowledgeKeysAdminAndStorage(t *testing.T) {
	k := newKB(t)
	editor := k.member(t, k.owner, k.orbit, "ed@example.com", "editor")
	viewer := k.member(t, k.owner, k.orbit, "vi@example.com", "viewer")
	b1 := k.base(t, "One")

	// Only admins manage keys; anonymous callers are not signed in.
	for _, tok := range []string{editor, viewer} {
		for _, c := range []struct{ m, p string }{{"GET", ""}, {"POST", ""}, {"PATCH", "/x"}, {"DELETE", "/x"}} {
			var body any
			if c.m == "POST" || c.m == "PATCH" {
				body = map[string]any{"name": "K"}
			}
			if resp, _ := k.do(t, c.m, k.orbit+"/knowledge-keys"+c.p, tok, body); resp.StatusCode != 403 {
				t.Fatalf("%s as non-admin: %d", c.m, resp.StatusCode)
			}
		}
	}
	if resp, _ := k.do(t, "GET", k.orbit+"/knowledge-keys", "", nil); resp.StatusCode != 401 {
		t.Fatalf("anonymous list: %d", resp.StatusCode)
	}

	// Validation.
	for name, body := range map[string]map[string]any{
		"no name":        {"name": " "},
		"long name":      {"name": strings.Repeat("n", 61)},
		"bad access":     {"name": "K", "access": "admin"},
		"scope no list":  {"name": "K", "all_bases": false},
		"scope empty":    {"name": "K", "all_bases": false, "library_ids": []string{}},
		"unknown base":   {"name": "K", "all_bases": false, "library_ids": []string{"nope"}},
		"past expiry":    {"name": "K", "expires_at": "2001-01-01T00:00:00Z"},
		"garbled expiry": {"name": "K", "expires_at": "tomorrow"},
	} {
		if resp, b := k.do(t, "POST", k.orbit+"/knowledge-keys", k.owner, body); resp.StatusCode != 422 {
			t.Fatalf("%s: %d %v", name, resp.StatusCode, b)
		}
	}

	// Create as an admin: the secret is shown once and only its hash is kept.
	resp, created := k.do(t, "POST", k.orbit+"/knowledge-keys", k.owner, map[string]any{"name": " Backend ", "access": "write", "all_bases": false, "library_ids": []string{b1, b1}})
	if resp.StatusCode != 201 {
		t.Fatalf("create: %d %v", resp.StatusCode, created)
	}
	secret := created["secret"].(string)
	key := created["key"].(map[string]any)
	id := key["id"].(string)
	if !strings.HasPrefix(secret, "mkb-") || len(secret) < 30 || key["name"] != "Backend" || key["access"] != "write" ||
		key["all_bases"] != false || len(key["library_ids"].([]any)) != 1 || key["prefix"] != secret[:10] {
		t.Fatalf("created key: %v %q", key, secret)
	}
	var hash []byte
	var prefix string
	if err := k.db.R.QueryRow(`SELECT key_hash, prefix FROM knowledge_keys WHERE id = ?`, id).Scan(&hash, &prefix); err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte(secret))
	if !bytes.Equal(hash, want[:]) || prefix == secret || strings.Contains(prefix, secret[10:]) {
		t.Fatalf("stored hash %x prefix %q", hash, prefix)
	}
	_, list := k.do(t, "GET", k.orbit+"/knowledge-keys", k.owner, nil)
	raw, _ := json.Marshal(list)
	if strings.Contains(string(raw), secret) || strings.Contains(string(raw), secret[10:]) || len(list["data"].([]any)) != 1 || list["max"] != 20.0 {
		t.Fatalf("list leaks or is wrong: %s", raw)
	}

	// Change: rename, switch to all bases and read-only, set and clear an expiry.
	resp, up := k.do(t, "PATCH", k.orbit+"/knowledge-keys/"+id, k.owner, map[string]any{"name": "Renamed", "access": "read", "all_bases": true, "expires_at": "2099-01-01T00:00:00Z"})
	if resp.StatusCode != 200 || up["name"] != "Renamed" || up["access"] != "read" || up["all_bases"] != true || len(up["library_ids"].([]any)) != 0 || up["expires_at"] == nil {
		t.Fatalf("patch: %d %v", resp.StatusCode, up)
	}
	if _, up = k.do(t, "PATCH", k.orbit+"/knowledge-keys/"+id, k.owner, map[string]any{"expires_at": ""}); up["expires_at"] != nil {
		t.Fatalf("expiry not cleared: %v", up)
	}
	if resp, _ = k.do(t, "PATCH", k.orbit+"/knowledge-keys/"+id, k.owner, map[string]any{"all_bases": false}); resp.StatusCode != 422 {
		t.Fatalf("narrowing without a base: %d", resp.StatusCode)
	}
	if resp, _ = k.do(t, "PATCH", k.orbit+"/knowledge-keys/nope", k.owner, map[string]any{"name": "x"}); resp.StatusCode != 404 {
		t.Fatalf("patch unknown: %d", resp.StatusCode)
	}

	// Revoke: the key stops working at once.
	if resp, _ := k.send(t, "GET", "/bases", secret, nil); resp.StatusCode != 200 {
		t.Fatalf("key before revoke: %d", resp.StatusCode)
	}
	if resp, _ = k.do(t, "DELETE", k.orbit+"/knowledge-keys/"+id, k.owner, nil); resp.StatusCode != 204 {
		t.Fatalf("revoke: %d", resp.StatusCode)
	}
	if resp, b := k.send(t, "GET", "/bases", secret, nil); resp.StatusCode != 401 || errCode(b) != "invalid_api_key" {
		t.Fatalf("revoked key: %d %v", resp.StatusCode, b)
	}
	if resp, _ = k.do(t, "DELETE", k.orbit+"/knowledge-keys/"+id, k.owner, nil); resp.StatusCode != 404 {
		t.Fatalf("revoke twice: %d", resp.StatusCode)
	}

	// The audit log records the changes, never the secret.
	_, au := k.do(t, "GET", k.orbit+"/audit?action=knowledge_key.*&limit=50", k.owner, nil)
	raw, _ = json.Marshal(au)
	for _, a := range []string{"knowledge_key.create", "knowledge_key.update", "knowledge_key.revoke"} {
		if !strings.Contains(string(raw), a) {
			t.Errorf("audit lacks %s: %s", a, raw)
		}
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("audit holds the secret")
	}
}

func TestKnowledgeKeyLimit(t *testing.T) {
	k := newKB(t)
	for i := 0; i < library.MaxKeys; i++ {
		k.key(t, map[string]any{"name": fmt.Sprintf("K%d", i)})
	}
	resp, b := k.do(t, "POST", k.orbit+"/knowledge-keys", k.owner, map[string]any{"name": "one too many"})
	if resp.StatusCode != 409 || errCode(b) != "too_many_keys" {
		t.Fatalf("21st key: %d %v", resp.StatusCode, b)
	}
	// The limit is per orbit.
	other, orbit2 := k.signUp(t, "bob@example.com")
	if resp, b := k.do(t, "POST", orbit2+"/knowledge-keys", other, map[string]any{"name": "mine"}); resp.StatusCode != 201 {
		t.Fatalf("other orbit: %d %v", resp.StatusCode, b)
	}
	// Revoking makes room.
	_, list := k.do(t, "GET", k.orbit+"/knowledge-keys", k.owner, nil)
	first := list["data"].([]any)[0].(map[string]any)["id"].(string)
	k.do(t, "DELETE", k.orbit+"/knowledge-keys/"+first, k.owner, nil)
	if resp, b := k.do(t, "POST", k.orbit+"/knowledge-keys", k.owner, map[string]any{"name": "again"}); resp.StatusCode != 201 {
		t.Fatalf("after revoke: %d %v", resp.StatusCode, b)
	}
}

func TestKnowledgeAPIAuth(t *testing.T) {
	k := newKB(t)
	k.base(t, "One")
	_, secret := k.key(t, map[string]any{"name": "K"})
	for name, tok := range map[string]string{"none": "", "garbage": "nonsense", "assistant prefix": "mk-abcdef", "unknown mkb": "mkb-" + strings.Repeat("a", 43), "console token": k.owner} {
		if resp, b := k.send(t, "GET", "/bases", tok, nil); resp.StatusCode != 401 || errCode(b) != "invalid_api_key" {
			t.Fatalf("%s: %d %v", name, resp.StatusCode, b)
		}
	}
	// A knowledge key opens nothing else.
	if resp, _ := k.do(t, "GET", "/api/v1/service/app", secret, nil); resp.StatusCode != 401 {
		t.Fatalf("knowledge key on the app API: %d", resp.StatusCode)
	}
	if resp, _ := k.do(t, "GET", k.orbit+"/libraries", secret, nil); resp.StatusCode != 401 {
		t.Fatalf("knowledge key on the console API: %d", resp.StatusCode)
	}
	if resp, _ := k.send(t, "GET", "/bases", secret, nil); resp.StatusCode != 200 {
		t.Fatalf("valid key: %d", resp.StatusCode)
	}
}

func TestKnowledgeKeyExpiry(t *testing.T) {
	k := newKB(t)
	id, secret := k.key(t, map[string]any{"name": "Soon", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	if resp, _ := k.send(t, "GET", "/bases", secret, nil); resp.StatusCode != 200 {
		t.Fatalf("before expiry: %d", resp.StatusCode)
	}
	if _, err := k.db.W.Exec(`UPDATE knowledge_keys SET expires_at = ? WHERE id = ?`, time.Now().Add(-time.Minute).UnixMilli(), id); err != nil {
		t.Fatal(err)
	}
	if resp, b := k.send(t, "GET", "/bases", secret, nil); resp.StatusCode != 401 || errCode(b) != "api_key_expired" {
		t.Fatalf("after expiry: %d %v", resp.StatusCode, b)
	}
	_, list := k.do(t, "GET", k.orbit+"/knowledge-keys", k.owner, nil)
	if list["data"].([]any)[0].(map[string]any)["expired"] != true {
		t.Fatalf("list should flag the expired key: %v", list)
	}
	// An expired key comes back with a new expiry or without one.
	k.do(t, "PATCH", k.orbit+"/knowledge-keys/"+id, k.owner, map[string]any{"expires_at": ""})
	if resp, _ := k.send(t, "GET", "/bases", secret, nil); resp.StatusCode != 200 {
		t.Fatalf("after clearing the expiry: %d", resp.StatusCode)
	}
}

func TestKnowledgeAPIUsageCounter(t *testing.T) {
	k := newKB(t)
	id, secret := k.key(t, map[string]any{"name": "K"})
	if calls, used := k.keyRow(t, id); calls != 0 || used != nil {
		t.Fatalf("fresh key: %d %v", calls, used)
	}
	for i := 0; i < 3; i++ {
		k.send(t, "GET", "/bases", secret, nil)
	}
	k.send(t, "GET", "/bases", "mkb-"+strings.Repeat("z", 43), nil) // a stranger is not counted
	calls, used := k.keyRow(t, id)
	if calls != 3 || used == nil {
		t.Fatalf("after 3 calls: %d %v", calls, used)
	}
	_, list := k.do(t, "GET", k.orbit+"/knowledge-keys", k.owner, nil)
	row := list["data"].([]any)[0].(map[string]any)
	if row["calls"] != 3.0 || row["last_used_at"] == nil {
		t.Fatalf("list: %v", row)
	}
}

func TestKnowledgeScopeAndAccess(t *testing.T) {
	k := newKB(t)
	a, b := k.base(t, "Alpha"), k.base(t, "Beta")
	_, all := k.key(t, map[string]any{"name": "all", "access": "write"})
	_, onlyA := k.key(t, map[string]any{"name": "a", "access": "write", "all_bases": false, "library_ids": []string{a}})
	_, readAll := k.key(t, map[string]any{"name": "ro"})

	list := func(key string) []string {
		resp, body := k.send(t, "GET", "/bases", key, nil)
		if resp.StatusCode != 200 {
			t.Fatalf("list: %d %v", resp.StatusCode, body)
		}
		var ids []string
		for _, x := range body["data"].([]any) {
			m := x.(map[string]any)
			if m["name"] == "" || m["kind"] != "internal" || m["documents"] == nil {
				t.Fatalf("base shape: %v", m)
			}
			ids = append(ids, m["id"].(string))
		}
		return ids
	}
	if got := list(all); len(got) != 2 {
		t.Fatalf("all: %v", got)
	}
	if got := list(onlyA); len(got) != 1 || got[0] != a {
		t.Fatalf("scoped: %v", got)
	}

	// A base outside the scope looks missing everywhere.
	for _, c := range []struct{ m, p string }{
		{"POST", "/bases/" + b + "/search"}, {"GET", "/bases/" + b + "/documents"}, {"POST", "/bases/" + b + "/documents"},
		{"GET", "/bases/" + b + "/documents/x"}, {"DELETE", "/bases/" + b + "/documents/x"}, {"GET", "/bases/" + b + "/documents/x/chunks"},
	} {
		var body any
		if c.m == "POST" && strings.HasSuffix(c.p, "/search") {
			body = map[string]any{"query": "x"}
		} else if c.m == "POST" {
			body = map[string]any{"name": "n.txt", "text": "t"}
		}
		if resp, bd := k.send(t, c.m, c.p, onlyA, body); resp.StatusCode != 404 {
			t.Fatalf("%s %s out of scope: %d %v", c.m, c.p, resp.StatusCode, bd)
		}
	}
	// A base of another orbit is out of reach even for an all-bases key.
	other, orbit2 := k.signUp(t, "bob@example.com")
	_, foreign := k.do(t, "POST", orbit2+"/libraries", other, map[string]any{"name": "Foreign"})
	if resp, _ := k.send(t, "POST", "/bases/"+foreign["id"].(string)+"/search", all, map[string]any{"query": "x"}); resp.StatusCode != 404 {
		t.Fatalf("foreign base: %d", resp.StatusCode)
	}
	if resp, _ := k.do(t, "POST", orbit2+"/knowledge-keys", other, map[string]any{"name": "x", "all_bases": false, "library_ids": []string{a}}); resp.StatusCode != 422 {
		t.Fatalf("a key cannot be scoped to another orbit's base: %d", resp.StatusCode)
	}

	// Read-only keys search and list but never touch documents.
	if resp, _ := k.send(t, "POST", "/bases/"+a+"/search", readAll, map[string]any{"query": "x"}); resp.StatusCode != 200 {
		t.Fatalf("read key search: %d", resp.StatusCode)
	}
	for _, c := range []struct{ m, p string }{
		{"GET", "/bases/" + a + "/documents"}, {"POST", "/bases/" + a + "/documents"}, {"GET", "/bases/" + a + "/documents/x"},
		{"PUT", "/bases/" + a + "/documents/x"}, {"DELETE", "/bases/" + a + "/documents/x"}, {"GET", "/bases/" + a + "/documents/x/chunks"},
	} {
		var body any
		if c.m == "POST" || c.m == "PUT" {
			body = map[string]any{"name": "n.txt", "text": "t"}
		}
		if resp, bd := k.send(t, c.m, c.p, readAll, body); resp.StatusCode != 403 || errCode(bd) != "key_read_only" {
			t.Fatalf("%s %s read-only: %d %v", c.m, c.p, resp.StatusCode, bd)
		}
	}

	// Changing a key's scope or access takes effect at once.
	_, ids := k.do(t, "GET", k.orbit+"/knowledge-keys", k.owner, nil)
	var scopedID string
	for _, x := range ids["data"].([]any) {
		if x.(map[string]any)["name"] == "a" {
			scopedID = x.(map[string]any)["id"].(string)
		}
	}
	k.do(t, "PATCH", k.orbit+"/knowledge-keys/"+scopedID, k.owner, map[string]any{"library_ids": []string{b}, "access": "read"})
	if got := list(onlyA); len(got) != 1 || got[0] != b {
		t.Fatalf("rescoped: %v", got)
	}
	if resp, _ := k.send(t, "GET", "/bases/"+b+"/documents", onlyA, nil); resp.StatusCode != 403 {
		t.Fatalf("downgraded key: %d", resp.StatusCode)
	}
	// Deleting a base drops it from the key's scope.
	k.do(t, "DELETE", k.orbit+"/libraries/"+b, k.owner, nil)
	if got := list(onlyA); len(got) != 0 {
		t.Fatalf("deleted base still listed: %v", got)
	}
	_, ids = k.do(t, "GET", k.orbit+"/knowledge-keys", k.owner, nil)
	for _, x := range ids["data"].([]any) {
		if x.(map[string]any)["id"] == scopedID && len(x.(map[string]any)["library_ids"].([]any)) != 0 {
			t.Fatalf("scope kept a deleted base: %v", x)
		}
	}
}

func TestKnowledgeDocumentsLifecycle(t *testing.T) {
	k := newKB(t)
	a := k.base(t, "Alpha")
	_, key := k.key(t, map[string]any{"name": "rw", "access": "write"})
	docs := "/bases/" + a + "/documents"

	// Create from JSON; processing is asynchronous and uses the base's pipeline.
	resp, d1 := k.send(t, "POST", docs, key, map[string]any{"name": "Shipping", "text": "Parcels ship in two working days. Express delivery takes one day."})
	if resp.StatusCode != 201 || d1["name"] != "Shipping.txt" || d1["status"] == nil || d1["id"] == nil {
		t.Fatalf("create json: %d %v", resp.StatusCode, d1)
	}
	id1 := d1["id"].(string)
	// ... and from a multipart file.
	resp, d2 := k.sendFile(t, "POST", docs, key, "returns.md", "# Returns\n\nReturns are accepted within thirty days of delivery.")
	if resp.StatusCode != 201 || d2["name"] != "returns.md" {
		t.Fatalf("create file: %d %v", resp.StatusCode, d2)
	}
	id2 := d2["id"].(string)
	k.waitReady(t, key, a, id1)
	ready := k.waitReady(t, key, a, id2)
	if ready["passages"].(float64) < 1 {
		t.Fatalf("no passages: %v", ready)
	}

	// Validation.
	for name, c := range map[string]struct {
		body map[string]any
		want int
	}{
		"empty text":       {map[string]any{"name": "a.txt", "text": " "}, 422},
		"no name":          {map[string]any{"text": "hello"}, 422},
		"unsupported type": {map[string]any{"name": "a.exe", "text": "hello"}, 422},
	} {
		if resp, b := k.send(t, "POST", docs, key, c.body); resp.StatusCode != c.want {
			t.Fatalf("%s: %d %v", name, resp.StatusCode, b)
		}
	}

	// List is paged; get shows the status.
	_, page := k.send(t, "GET", docs+"?limit=1", key, nil)
	if page["total"] != 2.0 || len(page["data"].([]any)) != 1 || page["limit"] != 1.0 {
		t.Fatalf("page 1: %v", page)
	}
	_, page2 := k.send(t, "GET", docs+"?limit=1&offset=1", key, nil)
	if len(page2["data"].([]any)) != 1 || page2["data"].([]any)[0].(map[string]any)["id"] == page["data"].([]any)[0].(map[string]any)["id"] {
		t.Fatalf("page 2: %v", page2)
	}
	_, past := k.send(t, "GET", docs+"?offset=50", key, nil)
	if len(past["data"].([]any)) != 0 || past["total"] != 2.0 {
		t.Fatalf("past the end: %v", past)
	}
	if resp, _ := k.send(t, "GET", docs+"/nope", key, nil); resp.StatusCode != 404 {
		t.Fatalf("unknown doc: %d", resp.StatusCode)
	}

	// Chunks.
	resp, ch := k.send(t, "GET", docs+"/"+id1+"/chunks", key, nil)
	chunks := ch["data"].([]any)
	if resp.StatusCode != 200 || len(chunks) < 1 || ch["total"].(float64) < 1 || !strings.Contains(chunks[0].(map[string]any)["content"].(string), "Parcels") {
		t.Fatalf("chunks: %d %v", resp.StatusCode, ch)
	}

	// Search finds the text.
	resp, sr := k.send(t, "POST", "/bases/"+a+"/search", key, map[string]any{"query": "express delivery", "top_k": 3, "score_threshold": 0.01})
	hits, _ := sr["hits"].([]any)
	if resp.StatusCode != 200 || len(hits) == 0 {
		t.Fatalf("search: %d %v", resp.StatusCode, sr)
	}
	h := hits[0].(map[string]any)
	doc := h["document"].(map[string]any)
	cit := h["citation"].(map[string]any)
	if !strings.Contains(h["content"].(string), "Express") || h["score"].(float64) <= 0 || doc["id"] != id1 || doc["name"] != "Shipping.txt" ||
		cit["document_id"] != id1 || cit["base_id"] != a || len(sr["citations"].([]any)) == 0 {
		t.Fatalf("hit shape: %v", sr)
	}

	// Replace: the document keeps its ID, is queued again and the new text wins.
	resp, rep := k.send(t, "PUT", docs+"/"+id1, key, map[string]any{"name": "Shipping", "text": "Everything now ships by drone within an hour."})
	if resp.StatusCode != 200 || rep["id"] != id1 || rep["status"] == nil {
		t.Fatalf("replace: %d %v", resp.StatusCode, rep)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, ch = k.send(t, "GET", docs+"/"+id1+"/chunks", key, nil)
		if cs := ch["data"].([]any); len(cs) > 0 && strings.Contains(cs[0].(map[string]any)["content"].(string), "drone") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("chunks after replace: %v", ch)
		}
		time.Sleep(20 * time.Millisecond)
	}
	k.waitReady(t, key, a, id1)
	if resp, rep = k.sendFile(t, "PUT", docs+"/"+id1, key, "Shipping.txt", "Back to parcels, two days."); resp.StatusCode != 200 || rep["id"] != id1 {
		t.Fatalf("replace by file: %d %v", resp.StatusCode, rep)
	}
	k.waitReady(t, key, a, id1)
	if resp, _ = k.send(t, "PUT", docs+"/nope", key, map[string]any{"name": "x", "text": "y"}); resp.StatusCode != 404 {
		t.Fatalf("replace unknown: %d", resp.StatusCode)
	}

	// Delete.
	if resp, _ = k.send(t, "DELETE", docs+"/"+id2, key, nil); resp.StatusCode != 204 {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if resp, _ = k.send(t, "GET", docs+"/"+id2, key, nil); resp.StatusCode != 404 {
		t.Fatalf("deleted doc: %d", resp.StatusCode)
	}
	if resp, _ = k.send(t, "DELETE", docs+"/"+id2, key, nil); resp.StatusCode != 404 {
		t.Fatalf("delete twice: %d", resp.StatusCode)
	}
	_, bases := k.send(t, "GET", "/bases", key, nil)
	if bases["data"].([]any)[0].(map[string]any)["documents"] != 1.0 {
		t.Fatalf("document count: %v", bases)
	}
}

func TestKnowledgeSearchOptions(t *testing.T) {
	k := newKB(t)
	a := k.base(t, "Alpha")
	_, key := k.key(t, map[string]any{"name": "rw", "access": "write"})
	resp, d := k.send(t, "POST", "/bases/"+a+"/documents", key, map[string]any{"name": "Policy", "text": "Refunds are paid within five days."})
	if resp.StatusCode != 201 {
		t.Fatal(resp.StatusCode)
	}
	k.waitReady(t, key, a, d["id"].(string))
	search := "/bases/" + a + "/search"
	for name, body := range map[string]map[string]any{
		"no query":  {"query": "  "},
		"top_k big": {"query": "x", "top_k": 500},
		"top_k neg": {"query": "x", "top_k": -1},
		"threshold": {"query": "x", "score_threshold": 2},
	} {
		if resp, b := k.send(t, "POST", search, key, body); resp.StatusCode != 422 {
			t.Fatalf("%s: %d %v", name, resp.StatusCode, b)
		}
	}
	if resp, b := k.send(t, "POST", search, key, map[string]any{"query": "refunds", "score_threshold": 0.01, "rerank": false}); resp.StatusCode != 200 || len(b["hits"].([]any)) != 1 {
		t.Fatalf("rerank off: %d %v", resp.StatusCode, b)
	}
	// A metadata filter is validated and applied as in retrieval testing.
	if resp, b := k.send(t, "POST", search, key, map[string]any{"query": "refunds", "metadata_filter": map[string]any{"all": []map[string]any{{"key": "lang", "op": "bogus", "value": "x"}}}}); resp.StatusCode != 422 {
		t.Fatalf("bad filter: %d %v", resp.StatusCode, b)
	}
	f := map[string]any{"all": []map[string]any{{"key": "lang", "op": "eq", "value": "de"}}}
	if resp, b := k.send(t, "POST", search, key, map[string]any{"query": "refunds", "score_threshold": 0.01, "metadata_filter": f}); resp.StatusCode != 200 || len(b["hits"].([]any)) != 0 {
		t.Fatalf("filter excluding the document: %d %v", resp.StatusCode, b)
	}
	// A query that matches nothing gives an empty list, not an error.
	if resp, b := k.send(t, "POST", search, key, map[string]any{"query": "xylophone", "score_threshold": 0.5}); resp.StatusCode != 200 || len(b["hits"].([]any)) != 0 {
		t.Fatalf("no match: %d %v", resp.StatusCode, b)
	}
}

func TestKnowledgeExternalBase(t *testing.T) {
	var lastBody map[string]any
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		lastBody = nil
		json.Unmarshal(raw, &lastBody)
		io.WriteString(w, `{"records":[{"content":"Delivery takes two days.","score":0.9,"title":"Delivery","metadata":{"a":1}}]}`)
	}))
	t.Cleanup(remote.Close)
	k := newKB(t)
	_, api := k.do(t, "POST", k.orbit+"/external-knowledge-apis", k.owner, map[string]any{"name": "Wiki", "endpoint": remote.URL + "/retrieve"})
	resp, ext := k.do(t, "POST", k.orbit+"/libraries", k.owner, map[string]any{"name": "Remote", "kind": "external",
		"external": map[string]any{"api_id": api["id"], "knowledge_id": "kb-7", "top_k": 4, "score_threshold": 0.2}})
	if resp.StatusCode != 201 {
		t.Fatalf("external base: %d %v", resp.StatusCode, ext)
	}
	id := ext["id"].(string)
	_, key := k.key(t, map[string]any{"name": "rw", "access": "write"})

	_, list := k.send(t, "GET", "/bases", key, nil)
	if m := list["data"].([]any)[0].(map[string]any); m["kind"] != "external" || m["id"] != id {
		t.Fatalf("list: %v", list)
	}
	resp, sr := k.send(t, "POST", "/bases/"+id+"/search", key, map[string]any{"query": "how long is delivery", "top_k": 2, "score_threshold": 0.4})
	hits, _ := sr["hits"].([]any)
	if resp.StatusCode != 200 || len(hits) != 1 {
		t.Fatalf("external search: %d %v", resp.StatusCode, sr)
	}
	h := hits[0].(map[string]any)
	if h["content"] != "Delivery takes two days." || h["external"] != true || h["citation"].(map[string]any)["external"] != true ||
		lastBody["query"] != "how long is delivery" || lastBody["top_k"] != 2.0 {
		t.Fatalf("external hit: %v body %v", h, lastBody)
	}
	// Documents belong to internal bases only, whatever the key may do.
	for _, c := range []struct{ m, p string }{
		{"GET", "/documents"}, {"POST", "/documents"}, {"GET", "/documents/x"}, {"PUT", "/documents/x"}, {"DELETE", "/documents/x"}, {"GET", "/documents/x/chunks"},
	} {
		var body any
		if c.m == "POST" || c.m == "PUT" {
			body = map[string]any{"name": "a.txt", "text": "t"}
		}
		if resp, b := k.send(t, c.m, "/bases/"+id+c.p, key, body); resp.StatusCode != 409 || errCode(b) != "external_base" {
			t.Fatalf("%s %s on external: %d %v", c.m, c.p, resp.StatusCode, b)
		}
	}
}

func TestKnowledgeUploadScanAndLimits(t *testing.T) {
	k := newKB(t, func(d *Deps) {
		d.FileScan = filescan.New(d.DB, d.Identity, filescan.Options{Log: slog.New(slog.DiscardHandler)})
		d.Billing = billing.New(d.DB, nil, billing.Options{OperatorEmails: []string{"ops@example.com"}})
	})
	ops, _ := k.signUp(t, "ops@example.com")
	a := k.base(t, "Alpha")
	_, key := k.key(t, map[string]any{"name": "rw", "access": "write"})
	docs := "/bases/" + a + "/documents"

	// An executable disguised as a PDF is stopped by the file scan, on create and on replace.
	pe := make([]byte, 256)
	copy(pe, "MZ")
	resp, body := k.sendFile(t, "POST", docs, key, "invoice.pdf", string(pe))
	wantRejected(t, "exe as pdf", resp, body, filescan.RuleExecutable)
	resp, first := k.sendFile(t, "POST", docs, key, "ok.txt", "fine")
	if resp.StatusCode != 201 {
		t.Fatalf("clean file: %d %v", resp.StatusCode, first)
	}
	firstID := first["id"].(string)
	resp, body = k.sendFile(t, "PUT", docs+"/"+firstID, key, "invoice.pdf", string(pe))
	wantRejected(t, "replace with an exe", resp, body, filescan.RuleExecutable)
	// The file is too large for the upload limit.
	if resp, _ := k.sendFile(t, "POST", docs, key, "big.txt", strings.Repeat("x", 2<<20)); resp.StatusCode != 413 && resp.StatusCode != 422 {
		t.Fatalf("too large: %d", resp.StatusCode)
	}

	// Plan: two documents. Callers outside the orbit hear only that a limit was reached.
	p := k.makePlan(t, ops, map[string]any{"name": "Docs", "max_documents": 2, "max_storage_mb": 1})
	k.do(t, "PUT", "/api/v1/operator/orbits/"+k.orbitI+"/plan", ops, map[string]string{"plan_id": p})
	if resp, _ := k.send(t, "POST", docs, key, map[string]any{"name": "two", "text": "second"}); resp.StatusCode != 201 {
		t.Fatalf("second document: %d", resp.StatusCode)
	}
	resp, body = k.send(t, "POST", docs, key, map[string]any{"name": "three", "text": "third"})
	if resp.StatusCode != 402 || errBody(body)["code"] != "plan_limit" || errBody(body)["message"] == "" || errBody(body)["max"] != nil || errBody(body)["plan"] != nil {
		t.Fatalf("third document: %d %v", resp.StatusCode, body)
	}
	if resp, body = k.sendFile(t, "POST", docs, key, "four.txt", "fourth"); resp.StatusCode != 402 {
		t.Fatalf("fourth document by file: %d %v", resp.StatusCode, body)
	}
	// Replacing a document needs no new slot.
	if resp, _ = k.send(t, "PUT", docs+"/"+firstID, key, map[string]any{"name": "again", "text": "again"}); resp.StatusCode != 200 {
		t.Fatalf("replace at the limit: %d", resp.StatusCode)
	}
}

func TestKnowledgeRateLimitPerKey(t *testing.T) {
	k := newKB(t)
	_, one := k.key(t, map[string]any{"name": "one"})
	_, two := k.key(t, map[string]any{"name": "two"})
	limited := false
	var retry string
	for i := 0; i < 400 && !limited; i++ {
		resp, b := k.send(t, "GET", "/bases", one, nil)
		if resp.StatusCode == 429 {
			limited, retry = true, resp.Header.Get("Retry-After")
			if errCode(b) != "rate_limited" {
				t.Fatalf("shape: %v", b)
			}
		}
	}
	if !limited || retry == "" {
		t.Fatalf("the key was never limited (retry %q)", retry)
	}
	if resp, _ := k.send(t, "GET", "/bases", two, nil); resp.StatusCode != 200 {
		t.Fatalf("another key must not be limited: %d", resp.StatusCode)
	}
}

func TestKnowledgeIPPolicy(t *testing.T) {
	k := newKB(t, func(d *Deps) { d.TrustProxy = true })
	a := k.base(t, "Alpha")
	idA, keyA := k.key(t, map[string]any{"name": "a"})
	_, keyB := k.key(t, map[string]any{"name": "b"})
	pid := createPolicy(t, k.env, k.orbit, k.owner, "Office", "203.0.113.0/24")
	xff := func(ip string) []string { return []string{"X-Forwarded-For", ip} }
	status := func(key, ip string) (int, string) {
		resp, b := k.send(t, "POST", "/bases/"+a+"/search", key, map[string]any{"query": "x"}, xff(ip)...)
		return resp.StatusCode, errCode(b)
	}

	// Open until a policy is set.
	if c, _ := status(keyA, "198.51.100.1"); c != 200 {
		t.Fatalf("no policy: %d", c)
	}
	st := setPoint(t, k.env, k.orbit, idA, "knowledge", k.owner, pid)
	if st["kind"] != "knowledge_key" || len(st["points"].([]any)) != 1 || st["points"].([]any)[0] != "knowledge" {
		t.Fatalf("assignment: %v", st)
	}
	if c, code := status(keyA, "198.51.100.1"); c != 403 || code != "ip_not_allowed" {
		t.Fatalf("outside: %d %s", c, code)
	}
	if c, _ := status(keyA, "203.0.113.7"); c != 200 {
		t.Fatalf("inside: %d", c)
	}
	// Every route of the API is guarded, and only for that key.
	if resp, b := k.send(t, "GET", "/bases", keyA, nil, xff("198.51.100.1")...); resp.StatusCode != 403 || errCode(b) != "ip_not_allowed" {
		t.Fatalf("list from outside: %d %v", resp.StatusCode, b)
	}
	if c, _ := status(keyB, "198.51.100.1"); c != 200 {
		t.Fatalf("another key is not guarded: %d", c)
	}
	// The key has no other access point.
	if resp, _ := k.do(t, "PUT", k.orbit+"/apps/"+idA+"/ip-policies/api", k.owner, map[string]any{"policy_ids": []string{pid}}); resp.StatusCode != 422 {
		t.Fatalf("api point on a knowledge key: %d", resp.StatusCode)
	}
	// The policy lists the key as a user.
	_, pols := k.do(t, "GET", k.orbit+"/ip-policies", k.owner, nil)
	used := pols["data"].([]any)[0].(map[string]any)["used_by"].([]any)
	if len(used) != 1 || used[0].(map[string]any)["app_kind"] != "knowledge_key" || used[0].(map[string]any)["access_point"] != "knowledge" || used[0].(map[string]any)["app_name"] != "a" {
		t.Fatalf("used_by: %v", used)
	}
	// Only admins set it.
	editor := k.member(t, k.owner, k.orbit, "ed@example.com", "editor")
	if resp, _ := k.do(t, "PUT", k.orbit+"/apps/"+idA+"/ip-policies/knowledge", editor, map[string]any{"policy_ids": []string{}}); resp.StatusCode != 403 {
		t.Fatalf("editor: %d", resp.StatusCode)
	}
	// Revoking the key drops its policies.
	k.do(t, "DELETE", k.orbit+"/knowledge-keys/"+idA, k.owner, nil)
	var n int
	k.db.R.QueryRow(`SELECT COUNT(*) FROM ip_policy_apps WHERE app_id = ?`, idA).Scan(&n)
	if n != 0 {
		t.Fatalf("assignments left behind: %d", n)
	}
	// Lifting the guard opens the key again.
	idC, keyC := k.key(t, map[string]any{"name": "c"})
	setPoint(t, k.env, k.orbit, idC, "knowledge", k.owner, pid)
	if c, _ := status(keyC, "198.51.100.1"); c != 403 {
		t.Fatalf("guarded: %d", c)
	}
	setPoint(t, k.env, k.orbit, idC, "knowledge", k.owner)
	if c, _ := status(keyC, "198.51.100.1"); c != 200 {
		t.Fatalf("unguarded: %d", c)
	}
}

// A custom role that reads knowledge may list the keys but not change them.
func TestKnowledgeKeysCustomRole(t *testing.T) {
	k := newKB(t)
	resp, role := k.do(t, "POST", k.orbit+"/roles", k.owner, map[string]any{"name": "Reader", "base_role": "admin", "access": map[string]string{"libraries": "view"}})
	if resp.StatusCode != 201 {
		t.Fatalf("create role: %d %v", resp.StatusCode, role)
	}
	tok := k.member(t, k.owner, k.orbit, "reader@example.com", "admin")
	_, me := k.do(t, "GET", "/api/v1/me", tok, nil)
	if resp, b := k.do(t, "PUT", k.orbit+"/members/"+me["id"].(string)+"/role", k.owner, map[string]string{"role_id": role["id"].(string)}); resp.StatusCode != 204 {
		t.Fatalf("assign: %d %v", resp.StatusCode, b)
	}
	if resp, _ := k.do(t, "GET", k.orbit+"/knowledge-keys", tok, nil); resp.StatusCode != 200 {
		t.Fatalf("list with view access: %d", resp.StatusCode)
	}
	resp, b := k.do(t, "POST", k.orbit+"/knowledge-keys", tok, map[string]any{"name": "K"})
	if resp.StatusCode != 403 || errCode(b) != "role_forbids" {
		t.Fatalf("create with view access: %d %v", resp.StatusCode, b)
	}
}
