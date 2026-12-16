package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type upload struct {
	auth     string
	file     []byte
	fileName string
	manifest string
	config   string
}

// fakeDebug answers like Mercury's /api/v1/plugin-debug/upload.
type fakeDebug struct {
	mu      sync.Mutex
	uploads []upload
	status  int // 0 means 201
}

func (f *fakeDebug) get() []upload {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]upload(nil), f.uploads...)
}

func newFakeDebug(t *testing.T) (*fakeDebug, *httptest.Server) {
	f := &fakeDebug{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/plugin-debug/upload" {
			http.NotFound(w, r)
			return
		}
		_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		mr := multipart.NewReader(r.Body, params["boundary"])
		u := upload{auth: r.Header.Get("Authorization")}
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			b, _ := io.ReadAll(p)
			switch p.FormName() {
			case "file":
				u.file, u.fileName = b, p.FileName()
			case "manifest":
				u.manifest = string(b)
			case "config":
				u.config = string(b)
			}
		}
		f.mu.Lock()
		status := f.status
		if status == 0 || status == 201 {
			f.uploads = append(f.uploads, u)
		}
		n := len(f.uploads)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if status != 0 && status != 201 {
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "invalid_debug_key", "message": "the debug key is invalid, revoked or expired"}})
			return
		}
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"connector_id": "c1", "name": "Fixture", "sha256": strings.Repeat("ab", 32), "size": len(u.file),
			"replaced": n > 1, "tools": []string{"greet", "fail"}, "expires_at": "2030-01-01T00:00:00Z"})
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func writeWasm(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("\x00asm\x01\x00\x00\x00"+content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPluginDebugParseArgs(t *testing.T) {
	e := env(map[string]string{"MERCURY_URL": "http://env:1/", "MERCURY_DEBUG_KEY": "mdk-abc"})
	g := &options{}
	o, err := parsePluginArgs([]string{"debug", "-watch", "-config", "a=1", "-config", "b=2", "-interval", "50ms", "-manifest", "m.json", "p.wasm"}, e, g)
	if err != nil {
		t.Fatal(err)
	}
	if o.url != "http://env:1" || o.key != "mdk-abc" || !o.watch || len(o.config) != 2 || o.interval != 50*time.Millisecond || o.manifest != "m.json" || o.path != "p.wasm" {
		t.Fatalf("%+v", o)
	}
	// Flags win; the global -url/-key before the command count too.
	o, err = parsePluginArgs([]string{"debug", "p.wasm", "-key", "mdk-flag"}, e, &options{url: "https://g.example"})
	if err != nil || o.key != "mdk-flag" || o.url != "https://g.example" {
		t.Fatalf("%v %+v", err, o)
	}
	for name, args := range map[string][]string{
		"no subcommand":  {},
		"bad subcommand": {"frob", "p.wasm"},
		"no file":        {"debug"},
		"two files":      {"debug", "a.wasm", "b.wasm"},
		"wrong key kind": {"debug", "-key", "mk-assistant", "p.wasm"},
		"bad interval":   {"debug", "-interval", "1ms", "p.wasm"},
		"bad flag":       {"debug", "-nope", "p.wasm"},
	} {
		if _, err := parsePluginArgs(args, e, &options{}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := parsePluginArgs([]string{"debug", "p.wasm"}, env(nil), &options{}); err == nil || !strings.Contains(err.Error(), "MERCURY_URL") {
		t.Errorf("missing url: %v", err)
	}
	if _, err := parsePluginArgs([]string{"debug", "p.wasm"}, env(map[string]string{"MERCURY_URL": "http://x"}), &options{}); err == nil || !strings.Contains(err.Error(), "debug key") {
		t.Errorf("missing key: %v", err)
	}
}

func TestPluginDebugUploadsOnce(t *testing.T) {
	f, srv := newFakeDebug(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "plug.wasm")
	writeWasm(t, path, "v1")
	mf := filepath.Join(dir, "m.json")
	os.WriteFile(mf, []byte(`{"name":"x"}`), 0o600)

	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"-url", srv.URL, "plugin", "debug", "-key", "mdk-secret", "-manifest", mf, "-config", "greeting=yo", path}, env(nil), &out, &errb)
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	got := f.get()
	if len(got) != 1 || got[0].auth != "Bearer mdk-secret" || !bytes.HasSuffix(got[0].file, []byte("v1")) || got[0].fileName != "plug.wasm" ||
		got[0].manifest != `{"name":"x"}` || got[0].config != `{"greeting":"yo"}` {
		t.Fatalf("upload: %+v", got)
	}
	if !strings.Contains(out.String(), "uploaded Fixture") || !strings.Contains(out.String(), "greet, fail") || !strings.Contains(out.String(), "abababab") {
		t.Fatalf("output: %q", out.String())
	}
}

func TestPluginDebugErrors(t *testing.T) {
	f, srv := newFakeDebug(t)
	path := filepath.Join(t.TempDir(), "plug.wasm")
	writeWasm(t, path, "v1")
	f.status = 401
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"-url", srv.URL, "plugin", "debug", "-key", "mdk-old", path}, env(nil), &out, &errb); code != exitAPI ||
		!strings.Contains(errb.String(), "invalid_debug_key") {
		t.Fatalf("revoked key: %d %q", code, errb.String())
	}
	if code := run(context.Background(), []string{"-url", srv.URL, "plugin", "debug", "-key", "mdk-x", filepath.Join(t.TempDir(), "missing.wasm")}, env(nil), &out, &errb); code != exitAPI {
		t.Fatalf("missing file: %d", code)
	}
	if code := run(context.Background(), []string{"-url", srv.URL, "plugin", "debug", "-key", "mdk-x", "-config", "novalue", path}, env(nil), &out, &errb); code != exitUsage {
		t.Fatalf("bad config: %d", code)
	}
	if code := run(context.Background(), []string{"plugin", "debug", "-key", "sk-x", path}, env(map[string]string{"MERCURY_URL": srv.URL}), &out, &errb); code != exitUsage {
		t.Fatalf("wrong key kind: %d", code)
	}
}

func TestPluginDebugWatchReuploadsOnChange(t *testing.T) {
	f, srv := newFakeDebug(t)
	path := filepath.Join(t.TempDir(), "plug.wasm")
	writeWasm(t, path, "v1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, errb safeBuf
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"-url", srv.URL, "plugin", "debug", "-key", "mdk-secret", "-watch", "-interval", "20ms", path}, env(nil), &out, &errb)
	}()
	waitFor(t, func() bool { return len(f.get()) == 1 }, "first upload")

	// Untouched: no more uploads.
	time.Sleep(150 * time.Millisecond)
	if n := len(f.get()); n != 1 {
		t.Fatalf("%d uploads without a change", n)
	}
	// A change in content (and a newer mtime) uploads again.
	writeWasm(t, path, "v2 is longer")
	future := time.Now().Add(2 * time.Second)
	os.Chtimes(path, future, future)
	waitFor(t, func() bool { return len(f.get()) == 2 }, "second upload")
	if got := f.get(); !bytes.HasSuffix(got[1].file, []byte("v2 is longer")) {
		t.Fatalf("second build: %q", got[1].file)
	}
	// Only the mtime changing counts as well.
	later := future.Add(5 * time.Second)
	os.Chtimes(path, later, later)
	waitFor(t, func() bool { return len(f.get()) == 3 }, "third upload")

	// A failed upload is reported and watching goes on.
	f.mu.Lock()
	f.status = 500
	f.mu.Unlock()
	writeWasm(t, path, "v4 broken upload")
	os.Chtimes(path, later.Add(5*time.Second), later.Add(5*time.Second))
	waitFor(t, func() bool {
		return strings.Contains(errb.String(), "500") || strings.Contains(errb.String(), "invalid_debug_key")
	}, "error report")
	select {
	case c := <-done:
		t.Fatalf("watch ended after a 500: %d", c)
	default:
	}
	cancel()
	select {
	case c := <-done:
		if c != exitOK {
			t.Fatalf("exit %d after Ctrl+C", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not stop")
	}
	if !strings.Contains(errb.String(), "watching") {
		t.Fatalf("stderr: %q", errb.String())
	}
}

func TestPluginDebugWatchEndsWhenKeyIsGone(t *testing.T) {
	f, srv := newFakeDebug(t)
	path := filepath.Join(t.TempDir(), "plug.wasm")
	writeWasm(t, path, "v1")
	var out, errb safeBuf
	done := make(chan int, 1)
	go func() {
		done <- run(context.Background(), []string{"-url", srv.URL, "plugin", "debug", "-key", "mdk-secret", "-watch", "-interval", "20ms", path}, env(nil), &out, &errb)
	}()
	waitFor(t, func() bool { return len(f.get()) == 1 }, "first upload")
	f.mu.Lock()
	f.status = 401
	f.mu.Unlock()
	writeWasm(t, path, "v2 changed")
	future := time.Now().Add(3 * time.Second)
	os.Chtimes(path, future, future)
	select {
	case c := <-done:
		if c != exitAPI {
			t.Fatalf("exit %d", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watch kept running with a dead key")
	}
}

type safeBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *safeBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
