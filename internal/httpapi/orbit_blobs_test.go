package httpapi

import (
	"context"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"mercury/internal/blob"
	"mercury/internal/flow"
	"mercury/internal/jobs"
	"mercury/internal/library"
)

func blobKeys(t *testing.T, s blob.Store) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	if err := s.List(context.Background(), "", func(k string) error { out[k] = true; return nil }); err != nil {
		t.Fatal(err)
	}
	return out
}

// Deleting an orbit removes its files from blob storage: library documents,
// agent files, log archives, logos and big flow outputs. Another orbit's files
// stay.
func TestDeleteOrbitRemovesItsBlobs(t *testing.T) {
	root := filepath.Join(t.TempDir(), "blobs")
	files := blob.NewFS(root)
	ctx := context.Background()
	put := func(key string) {
		t.Helper()
		if err := files.Put(ctx, key, strings.NewReader("data"), 4); err != nil {
			t.Fatal(err)
		}
	}
	e := newEnv(t, func(d *Deps) {
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		d.Storage = files
		d.Studio.SetBlobs(files)
		q := jobs.NewQueue(d.DB, log)
		d.Library = library.New(d.DB, d.Identity, d.Studio, q, library.Options{Blobs: blob.Prefix(files, "files/"), Log: log})
		d.Flows = flow.New(d.DB, d.Identity, nil, flow.Options{Log: log, Blobs: blob.Prefix(files, "flow-outputs/")})
	})
	ann, orbit := e.signUp(t, "ann@example.com")
	bob, bobOrbit := e.signUp(t, "bob@example.com")
	orbitID := strings.TrimPrefix(orbit, "/api/v1/orbits/")
	bobID := strings.TrimPrefix(bobOrbit, "/api/v1/orbits/")

	// Library document, agent file.
	_, lib := e.do(t, "POST", orbit+"/libraries", ann, map[string]any{"name": "Справка"})
	e.uploadFile(t, orbit+"/libraries/"+lib["id"].(string)+"/documents", ann, "a.txt", "a library document")
	_, asst := e.do(t, "POST", orbit+"/assistants", ann, map[string]string{"name": "Agent"})
	e.uploadFile(t, orbit+"/assistants/"+asst["id"].(string)+"/files", ann, "notes.txt", "an agent file with some text")
	// Log archive files and logos, as the archive job and the logo upload name them.
	put("log-archives/" + orbitID + "/2026-01-01-0-aaaa.jsonl.gz")
	put("log-archives/" + orbitID + "/2026-01-02-0-bbbb.jsonl.gz")
	put("branding/" + orbitID + "/abc")
	// Another orbit's files, including one with a name that starts the same way.
	_, bobAsst := e.do(t, "POST", bobOrbit+"/assistants", bob, map[string]string{"name": "Agent"})
	e.uploadFile(t, bobOrbit+"/assistants/"+bobAsst["id"].(string)+"/files", bob, "notes.txt", "bob's agent file")
	put("log-archives/" + bobID + "/2026-01-01-0-cccc.jsonl.gz")
	put("branding/" + bobID + "/def")

	before := blobKeys(t, files)
	if len(before) != 8 {
		t.Fatalf("keys before: %v", before)
	}
	if resp, body := e.do(t, "DELETE", orbit, ann, map[string]string{"confirm": "ann"}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: %d %v", resp.StatusCode, body)
	}
	left := blobKeys(t, files)
	for k := range left {
		if strings.Contains(k, orbitID) {
			t.Errorf("a file of the deleted orbit is still stored: %s", k)
		}
	}
	// Bob keeps his archive, logo, agent file (3 keys).
	if len(left) != 3 || !left["log-archives/"+bobID+"/2026-01-01-0-cccc.jsonl.gz"] || !left["branding/"+bobID+"/def"] {
		t.Fatalf("keys after: %v", left)
	}
	count := 0
	filepath.WalkDir(filepath.Join(root, "files"), func(_ string, d fs.DirEntry, _ error) error {
		if d != nil && !d.IsDir() {
			count++
		}
		return nil
	})
	if count != 0 {
		t.Fatalf("library files left: %d", count)
	}
}

// A plugin module the orbit uploaded goes with it unless another orbit uses it.
func TestDeleteOrbitRemovesPluginFiles(t *testing.T) {
	pe := newPluginEnv(t)
	pe.install(t)
	count := func() (n int) {
		filepath.WalkDir(pe.dir, func(p string, d fs.DirEntry, _ error) error {
			if d != nil && !d.IsDir() && strings.HasSuffix(p, ".wasm") {
				n++
			}
			return nil
		})
		return n
	}
	if count() != 1 {
		t.Fatalf("plugin files before: %d", count())
	}
	if resp, body := pe.do(t, "DELETE", pe.orbit, pe.ann, map[string]string{"confirm": "ann"}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: %d %v", resp.StatusCode, body)
	}
	if count() != 0 {
		t.Fatalf("plugin files after: %d", count())
	}
}
