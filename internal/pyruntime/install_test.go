package pyruntime

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sumHex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// fakeBuild is a tiny archive with the files an install looks for.
func fakeBuild(t *testing.T) []byte {
	return makeTarGz(t,
		ent{name: "python/", typ: '5', mode: 0o755},
		ent{name: "python/python.exe", body: "MZ", mode: 0o755},
		ent{name: "python/bin/python3", body: "#!/bin/sh\n", mode: 0o755},
	)
}

func newTestManager(t *testing.T, o Options) *Manager {
	t.Helper()
	if o.DataDir == "" {
		o.DataDir = t.TempDir()
	}
	m, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m
}

func TestNothingHappensUntilInstall(t *testing.T) {
	dir := t.TempDir()
	m := newTestManager(t, Options{DataDir: dir})
	if s := m.Status(); s.State != StateNotInstalled || m.Ready() {
		t.Fatalf("%+v", s)
	}
	if _, err := os.Stat(filepath.Join(dir, "python")); err == nil {
		t.Fatal("a folder was made for a runtime nobody installed")
	}
	if st := m.PoolStats(); st.Warm != 0 || st.Runs != 0 {
		t.Fatalf("%+v", st)
	}
	_, _, err := m.Run(t.Context(), "def main(i): return {}", nil, time.Second)
	if codeOf(err) != CodeUnavailable {
		t.Fatalf("%v", err)
	}
}

func TestInstallRefusesChecksumMismatch(t *testing.T) {
	data := fakeBuild(t)
	archive := filepath.Join(t.TempDir(), "python.tar.gz")
	if err := os.WriteFile(archive, data, 0o600); err != nil {
		t.Fatal(err)
	}
	m := newTestManager(t, Options{Archive: archive, Asset: &Asset{Name: "x.tar.gz", SHA256: sumHex([]byte("something else"))}})
	if err := m.Install(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "failure", func() bool { return m.Status().State == StateFailed })
	s := m.Status()
	if !strings.Contains(s.Error, "checksum") || !s.Offline {
		t.Fatalf("%+v", s)
	}
	if _, err := os.Stat(m.tagDir()); err == nil {
		t.Fatal("an archive with the wrong checksum was unpacked")
	}
	if entries, _ := filepath.Glob(filepath.Join(m.dir, ".tmp-*")); len(entries) != 0 {
		t.Fatalf("left over: %v", entries)
	}
	if m.Ready() {
		t.Fatal("ready")
	}
}

func TestDownloadVerifiesBeforeUnpacking(t *testing.T) {
	data := fakeBuild(t)
	var asked string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.EscapedPath()
		w.Write(data)
	}))
	defer srv.Close()

	// A wrong sum: refused, nothing unpacked, the download is removed.
	m := newTestManager(t, Options{DownloadURL: srv.URL, Asset: &Asset{Name: "cpython-3.12.99+1-x.tar.gz", SHA256: sumHex([]byte("nope"))}})
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.download(); !errors.Is(err, ErrChecksum) {
		t.Fatalf("want a checksum error, got %v", err)
	}
	if !strings.Contains(asked, Release+"/cpython-3.12.99%2B1-x.tar.gz") {
		t.Fatalf("asked for %q", asked)
	}
	if _, err := os.Stat(filepath.Join(m.dir, "download")); err == nil {
		t.Fatal("the bad download was kept")
	}
	if _, err := os.Stat(m.tagDir()); err == nil {
		t.Fatal("unpacked")
	}

	// The right sum: downloaded, then unpacked into place in one rename.
	m2 := newTestManager(t, Options{DownloadURL: srv.URL, Asset: &Asset{Name: "a.tar.gz", SHA256: sumHex(data)}})
	if err := os.MkdirAll(m2.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path, cleanup, err := m2.download()
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if err := m2.unpack(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m2.baseInterpreter()); err != nil {
		t.Fatalf("not in place: %v", err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(m2.dir, ".tmp-*")); len(leftovers) != 0 {
		t.Fatalf("temp folder left: %v", leftovers)
	}
}

func TestDownloadHTTPErrorFails(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	m := newTestManager(t, Options{DownloadURL: srv.URL, Asset: &Asset{Name: "a.tar.gz", SHA256: sumHex(nil)}})
	if err := m.Install(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "failure", func() bool { return m.Status().State == StateFailed })
	if !strings.Contains(m.Status().Error, "404") {
		t.Fatalf("%q", m.Status().Error)
	}
	// A failed install can be tried again.
	if err := m.Install(); err != nil {
		t.Fatalf("retry: %v", err)
	}
	waitFor(t, "second failure", func() bool { return m.Status().State == StateFailed })
}

func TestUnpackRefusesArchiveWithoutPython(t *testing.T) {
	data := makeTarGz(t, ent{name: "python/readme.txt", body: "x"})
	m := newTestManager(t, Options{Asset: &Asset{Name: "a", SHA256: sumHex(data)}})
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "a.tar.gz")
	os.WriteFile(p, data, 0o600)
	if err := m.unpack(p); err == nil || !strings.Contains(err.Error(), "no Python") {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(m.tagDir()); err == nil {
		t.Fatal("renamed into place")
	}
}

func TestInstallTwiceIsRefused(t *testing.T) {
	m := newTestManager(t, Options{Interpreter: "python", Asset: &Asset{Name: "a", SHA256: "00"}})
	if err := m.Install(); !errors.Is(err, ErrAlreadyReady) {
		t.Fatalf("%v", err)
	}
}

func TestStartupPicksUpAnInstalledRuntime(t *testing.T) {
	dir := t.TempDir()
	m := newTestManager(t, Options{DataDir: dir})
	exe := m.baseInterpreter()
	m.Close()
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(exe, []byte("x"), 0o755)
	// New finds it: it is "installing" while the environment is checked (which fails here: not a real Python).
	m2 := newTestManager(t, Options{DataDir: dir})
	if s := m2.Status(); s.State == StateNotInstalled {
		t.Fatalf("an installed runtime was not detected: %+v", s)
	}
	waitFor(t, "environment failure", func() bool { return m2.Status().State == StateFailed })
}

func TestLeftoversOfACutInstallAreCleaned(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{".tmp-x-1", "download"} {
		os.MkdirAll(filepath.Join(dir, "python", p), 0o755)
	}
	newTestManager(t, Options{DataDir: dir})
	for _, p := range []string{".tmp-x-1", "download"} {
		if _, err := os.Stat(filepath.Join(dir, "python", p)); err == nil {
			t.Fatalf("%s kept", p)
		}
	}
}

func TestDisabledManagerDoesNothing(t *testing.T) {
	dir := t.TempDir()
	m := newTestManager(t, Options{DataDir: dir, Disabled: true})
	// Even an installed runtime is left alone.
	exe := m.baseInterpreter()
	os.MkdirAll(filepath.Dir(exe), 0o755)
	os.WriteFile(exe, []byte("x"), 0o755)
	m2 := newTestManager(t, Options{DataDir: dir, Disabled: true})
	if s := m2.Status(); s.State != StateNotInstalled || m2.Ready() {
		t.Fatalf("%+v", s)
	}
	if err := m2.Install(); !errors.Is(err, ErrDisabled) {
		t.Fatalf("%v", err)
	}
}

// A relative data folder (-data ./data) still gives absolute interpreter
// paths: Python runs in its own working folder, where a relative path would
// point nowhere.
func TestRelativeDataDirGivesAbsolutePaths(t *testing.T) {
	t.Chdir(t.TempDir())
	m := newTestManager(t, Options{DataDir: "data"})
	for _, p := range []string{m.baseInterpreter(), m.envPython(), m.envDir()} {
		if !filepath.IsAbs(p) {
			t.Fatalf("%s is relative", p)
		}
	}
}

func TestStaleRunFoldersOfAKilledServerAreCleaned(t *testing.T) {
	for _, installed := range []bool{false, true} {
		t.Run(fmt.Sprint("installed=", installed), func(t *testing.T) { staleRuns(t, installed) })
	}
}

func staleRuns(t *testing.T, installed bool) {
	dir := t.TempDir()
	if installed { // the usual case: a restart of a server that has Python
		exe := newTestManager(t, Options{DataDir: dir}).baseInterpreter()
		if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(exe, []byte("x"), 0o755)
	}
	tmp := filepath.Join(dir, "python", "tmp")
	old, fresh := filepath.Join(tmp, "run-111", "work"), filepath.Join(tmp, "run-222", "work")
	for _, p := range []string{old, fresh} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(filepath.Dir(old), past, past); err != nil {
		t.Fatal(err)
	}
	newTestManager(t, Options{DataDir: dir})
	if _, err := os.Stat(filepath.Dir(old)); err == nil {
		t.Fatal("a folder from a killed server was kept")
	}
	if _, err := os.Stat(filepath.Dir(fresh)); err != nil {
		t.Fatal("a folder that may belong to a live process was removed")
	}
}
