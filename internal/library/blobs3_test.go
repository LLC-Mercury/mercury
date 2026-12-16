package library

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mercury/internal/blob"
	"mercury/internal/blob/blobtest"
)

// Upload, indexing, search and delete with the files in S3 instead of on disk.
func TestFilesInObjectStorage(t *testing.T) {
	f := blobtest.New("AK", "SK", "us-east-1", "bkt", true)
	defer f.Close()
	st, err := blob.NewS3(blob.S3Config{Endpoint: f.URL, Bucket: "bkt", AccessKey: "AK", SecretKey: "SK", Prefix: "mercury", PathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	var filesDir string
	e := setupWith(t, func(o *Options) {
		o.Blobs = blob.Prefix(st, "files/")
		o.TmpDir = filepath.Join(t.TempDir(), "spool")
		filesDir = o.FilesDir
	})
	ctx := context.Background()
	lib, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "S3", CredentialID: e.cred, EmbeddingModel: "emb"})
	if err != nil {
		t.Fatal(err)
	}
	d1 := e.upload(t, lib.ID, "delivery.md", delivery)
	d2 := e.upload(t, lib.ID, "copy.md", delivery) // same bytes: one object
	e.upload(t, lib.ID, "returns.txt", returns)
	for _, d := range e.wait(t, lib.ID) {
		if d.Status != "ready" || d.Passages == 0 {
			t.Fatalf("document %s: %s %s", d.Name, d.Status, d.Error)
		}
	}
	keys := f.Keys()
	if len(keys) != 2 {
		t.Fatalf("objects %v", keys)
	}
	for _, k := range keys {
		if !strings.HasPrefix(k, "mercury/files/") || len(k) != len("mercury/files/ab/")+64 {
			t.Fatalf("unexpected key %q", k)
		}
	}
	if f.Count("PUT") != 2 {
		t.Fatalf("%d uploads for two different files", f.Count("PUT"))
	}
	if _, err := os.Stat(filesDir); err == nil {
		t.Fatal("files were also written to the local disk")
	}
	if entries, _ := os.ReadDir(filepath.Join(filepath.Dir(filesDir), "spool")); len(entries) != 0 {
		t.Fatalf("spool not cleaned: %d files", len(entries))
	}
	res, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка в Москве"})
	if err != nil || len(res.Hits) == 0 {
		t.Fatalf("search: %v %v", res, err)
	}
	// The file is read back from S3 for a reindex.
	if _, err := e.s.DocumentAction(ctx, e.orbit, lib.ID, d1.ID, "owner", "reindex"); err != nil {
		t.Fatal(err)
	}
	for _, d := range e.wait(t, lib.ID) {
		if d.Status != "ready" {
			t.Fatalf("reindex: %s %s", d.Status, d.Error)
		}
	}
	// A shared object stays until its last document goes.
	if err := e.s.DeleteDocument(ctx, e.orbit, lib.ID, d1.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if len(f.Keys()) != 2 {
		t.Fatalf("shared object removed early: %v", f.Keys())
	}
	if err := e.s.DeleteDocument(ctx, e.orbit, lib.ID, d2.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if len(f.Keys()) != 1 {
		t.Fatalf("object kept: %v", f.Keys())
	}
	if err := e.s.DeleteLibrary(ctx, e.orbit, lib.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if len(f.Keys()) != 0 {
		t.Fatalf("objects left: %v", f.Keys())
	}
	if f.BadSignatures() != 0 {
		t.Fatalf("%d bad signatures", f.BadSignatures())
	}
}
