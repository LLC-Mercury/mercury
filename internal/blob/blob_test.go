package blob_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"mercury/internal/blob"
	"mercury/internal/blob/blobtest"
)

func contract(t *testing.T, s blob.Store) {
	t.Helper()
	ctx := context.Background()
	if err := s.Ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}
	if _, err := s.Stat(ctx, "files/ab/x"); !errors.Is(err, blob.ErrNotFound) {
		t.Fatalf("stat missing: %v", err)
	}
	if _, err := s.Get(ctx, "files/ab/x"); !errors.Is(err, blob.ErrNotFound) {
		t.Fatalf("get missing: %v", err)
	}
	payload := bytes.Repeat([]byte("héllo wörld "), 1000)
	if err := s.Put(ctx, "files/ab/x", bytes.NewReader(payload), int64(len(payload))); err != nil {
		t.Fatal(err)
	}
	// A reader that cannot seek.
	if err := s.Put(ctx, "files/cd/y z+&.json", io.MultiReader(strings.NewReader("abc"), strings.NewReader("def")), 6); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "other/empty", strings.NewReader(""), 0); err != nil {
		t.Fatal(err)
	}
	info, err := s.Stat(ctx, "files/ab/x")
	if err != nil || info.Size != int64(len(payload)) {
		t.Fatalf("stat %+v %v", info, err)
	}
	got, err := blob.ReadAll(ctx, s, "files/ab/x")
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("round trip failed: %v", err)
	}
	if got, _ := blob.ReadAll(ctx, s, "files/cd/y z+&.json"); string(got) != "abcdef" {
		t.Fatalf("odd key: %q", got)
	}
	// Replacing works.
	if err := s.Put(ctx, "files/ab/x", strings.NewReader("new"), 3); err != nil {
		t.Fatal(err)
	}
	if got, _ := blob.ReadAll(ctx, s, "files/ab/x"); string(got) != "new" {
		t.Fatalf("replace: %q", got)
	}
	// Listing by prefix (the fake pages by 2).
	for _, k := range []string{"files/ef/1", "files/ef/2"} {
		if err := s.Put(ctx, k, strings.NewReader("1"), 1); err != nil {
			t.Fatal(err)
		}
	}
	var keys []string
	if err := s.List(ctx, "files/", func(k string) error { keys = append(keys, k); return nil }); err != nil {
		t.Fatal(err)
	}
	sort.Strings(keys)
	want := []string{"files/ab/x", "files/cd/y z+&.json", "files/ef/1", "files/ef/2"}
	if strings.Join(keys, "|") != strings.Join(want, "|") {
		t.Fatalf("list %v", keys)
	}
	stop := errors.New("stop")
	if err := s.List(ctx, "files/", func(string) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("callback error not passed: %v", err)
	}
	// Delete, twice.
	for i := 0; i < 2; i++ {
		if err := s.Delete(ctx, "files/ab/x"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Stat(ctx, "files/ab/x"); !errors.Is(err, blob.ErrNotFound) {
		t.Fatalf("still there: %v", err)
	}
	// Bad keys are refused.
	for _, k := range []string{"", "/abs", "a/../b", "a//b", `a\b`, "a/./b"} {
		if err := s.Put(ctx, k, strings.NewReader("x"), 1); err == nil {
			t.Fatalf("key %q accepted", k)
		}
	}
	// The prefixed view.
	p := blob.Prefix(s, "files/")
	if got, _ := blob.ReadAll(ctx, p, "ef/1"); string(got) != "1" {
		t.Fatalf("prefixed get: %q", got)
	}
	var pk []string
	_ = p.List(ctx, "ef/", func(k string) error { pk = append(pk, k); return nil })
	sort.Strings(pk)
	if strings.Join(pk, "|") != "ef/1|ef/2" {
		t.Fatalf("prefixed list %v", pk)
	}
}

func TestFS(t *testing.T) {
	root := filepath.Join(t.TempDir(), "data")
	s := blob.NewFS(root)
	contract(t, s)
	// The layout is the plain path under the root: existing data directories work as they are.
	if err := s.Put(context.Background(), "files/aa/aabb", strings.NewReader("hi"), 2); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "files", "aa", "aabb")); err != nil || string(b) != "hi" {
		t.Fatalf("layout: %v", err)
	}
	// Wrong size is an error and leaves nothing behind.
	if err := s.Put(context.Background(), "files/bb/short", strings.NewReader("hi"), 5); err == nil {
		t.Fatal("short body accepted")
	}
	if _, err := s.Stat(context.Background(), "files/bb/short"); err == nil {
		t.Fatal("partial object visible")
	}
	// PutFile moves a file in; deleting the last object removes its empty folder.
	src := filepath.Join(t.TempDir(), "up")
	_ = os.WriteFile(src, []byte("moved"), 0o600)
	if err := blob.PutFile(context.Background(), s, "files/cc/moved", src); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(src); err == nil {
		t.Fatal("source left behind")
	}
	_ = s.Delete(context.Background(), "files/cc/moved")
	if _, err := os.Stat(filepath.Join(root, "files", "cc")); err == nil {
		t.Fatal("empty folder kept")
	}
	// Temp files are not listed.
	_ = os.WriteFile(filepath.Join(root, "files", ".tmp-1"), []byte("x"), 0o600)
	_ = s.List(context.Background(), "files/", func(k string) error {
		if strings.Contains(k, ".tmp-") {
			t.Fatalf("listed %q", k)
		}
		return nil
	})
}

func newS3(t *testing.T, pathStyle bool, endpoint func(f *blobtest.FakeS3) string) (*blob.S3, *blobtest.FakeS3) {
	t.Helper()
	f := blobtest.New("AKIATEST", "s3cr3t/KEY+value", "eu-test-1", "mybucket", pathStyle)
	t.Cleanup(f.Close)
	s, err := blob.NewS3(blob.S3Config{Endpoint: endpoint(f), Bucket: "mybucket", Region: "eu-test-1",
		AccessKey: "AKIATEST", SecretKey: "s3cr3t/KEY+value", Prefix: "mercury", PathStyle: pathStyle})
	if err != nil {
		t.Fatal(err)
	}
	return s, f
}

func TestS3PathStyleSignedAndPrefixed(t *testing.T) {
	s, f := newS3(t, true, func(f *blobtest.FakeS3) string { return f.URL })
	contract(t, s)
	if f.BadSignatures() != 0 {
		t.Fatalf("%d requests failed signature checks", f.BadSignatures())
	}
	// Over plain http the body is covered by the signature; the keys sit under the prefix.
	if f.Unsigned() != 0 {
		t.Fatal("plain http used UNSIGNED-PAYLOAD")
	}
	for _, k := range f.Keys() {
		if !strings.HasPrefix(k, "mercury/") {
			t.Fatalf("key %q outside the prefix", k)
		}
	}
	if b, ok := f.Object("mercury/files/cd/y z+&.json"); !ok || string(b) != "abcdef" {
		t.Fatal("object missing under the prefix")
	}
}

func TestS3VirtualHostedStyle(t *testing.T) {
	f := blobtest.New("AK", "SK", "us-east-1", "bkt", false)
	defer f.Close()
	addr := strings.TrimPrefix(f.URL, "http://")
	hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, n, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, n, addr)
	}}}
	s, err := blob.NewS3(blob.S3Config{Endpoint: "http://s3.example.test:9000", Bucket: "bkt", AccessKey: "AK", SecretKey: "SK", Client: hc})
	if err != nil {
		t.Fatal(err)
	}
	contract(t, s)
	if f.BadSignatures() != 0 {
		t.Fatalf("%d bad signatures", f.BadSignatures())
	}
}

func TestS3WrongSecretIsRefused(t *testing.T) {
	f := blobtest.New("AK", "right", "us-east-1", "b", true)
	defer f.Close()
	s, _ := blob.NewS3(blob.S3Config{Endpoint: f.URL, Bucket: "b", AccessKey: "AK", SecretKey: "wrong", PathStyle: true})
	err := s.Put(context.Background(), "k", strings.NewReader("x"), 1)
	if err == nil || strings.Contains(err.Error(), "wrong") || !strings.Contains(err.Error(), "SignatureDoesNotMatch") {
		t.Fatalf("got %v", err)
	}
	if f.BadSignatures() != 1 {
		t.Fatalf("a 403 must not be retried: %d", f.BadSignatures())
	}
}

func TestS3RetriesServerErrors(t *testing.T) {
	s, f := newS3(t, true, func(f *blobtest.FakeS3) string { return f.URL })
	f.FailNext(2)
	body := bytes.Repeat([]byte("z"), 50_000)
	if err := s.Put(context.Background(), "files/r", bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatalf("put after two 503s: %v", err)
	}
	if b, _ := f.Object("mercury/files/r"); !bytes.Equal(b, body) {
		t.Fatal("body damaged by the retry")
	}
	f.FailNext(10)
	start := time.Now()
	err := s.Put(context.Background(), "files/r2", strings.NewReader("x"), 1)
	if err == nil || !strings.Contains(err.Error(), "SlowDown") {
		t.Fatalf("expected an error after the retries: %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("too slow")
	}
}

func TestS3SizeCapAndConfig(t *testing.T) {
	s, _ := newS3(t, true, func(f *blobtest.FakeS3) string { return f.URL })
	if err := s.Put(context.Background(), "k", strings.NewReader("x"), blob.MaxObjectSize+1); err == nil {
		t.Fatal("over 5 GB accepted")
	}
	if err := s.Put(context.Background(), "k", strings.NewReader("xy"), 5); err == nil {
		t.Fatal("short body accepted")
	}
	for _, c := range []blob.S3Config{{}, {Bucket: "b", AccessKey: "a"}, {Bucket: "b", AccessKey: "a", SecretKey: "s", Endpoint: "ftp://x"}} {
		if _, err := blob.NewS3(c); err == nil {
			t.Fatalf("%+v accepted", c)
		}
	}
}

func deletePrefixContract(t *testing.T, s blob.Store) {
	t.Helper()
	ctx := context.Background()
	for _, k := range []string{"logs/o1/a", "logs/o1/b/c", "logs/o10/a", "logs/o2/a"} {
		if err := s.Put(ctx, k, strings.NewReader("x"), 1); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := blob.DeletePrefix(ctx, s, "logs/o1/"); err != nil || n != 2 {
		t.Fatalf("DeletePrefix: %d %v", n, err)
	}
	var left []string
	s.List(ctx, "logs/", func(k string) error { left = append(left, k); return nil })
	sort.Strings(left)
	if strings.Join(left, ",") != "logs/o10/a,logs/o2/a" {
		t.Fatalf("left: %v", left)
	}
	if n, err := blob.DeletePrefix(ctx, s, "logs/none/"); err != nil || n != 0 {
		t.Fatalf("empty prefix match: %d %v", n, err)
	}
	if _, err := blob.DeletePrefix(ctx, s, ""); err == nil {
		t.Fatal("an empty prefix would wipe the store")
	}
}

func TestDeletePrefix(t *testing.T) {
	t.Run("fs", func(t *testing.T) { deletePrefixContract(t, blob.NewFS(filepath.Join(t.TempDir(), "d"))) })
	t.Run("s3", func(t *testing.T) {
		s, _ := newS3(t, true, func(f *blobtest.FakeS3) string { return f.URL })
		deletePrefixContract(t, s)
	})
}
