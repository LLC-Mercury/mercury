package pyruntime

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests really run Python. They use the managed runtime installed from
// MERCURY_TEST_PYTHON_ARCHIVE (the pinned install_only build for this
// platform), else the interpreter named by MERCURY_TEST_PYTHON, else skip.

var (
	realOnce   sync.Once
	realPath   string
	realErr    error
	realDir    string
	realViaPBS bool
	realBase   string // the managed build's own python, not its environment's
)

func realPython(t *testing.T) string {
	t.Helper()
	realOnce.Do(func() {
		if arch := os.Getenv("MERCURY_TEST_PYTHON_ARCHIVE"); arch != "" {
			var err error
			if realDir, err = os.MkdirTemp("", "mercury-pytest-"); err != nil {
				realErr = err
				return
			}
			m, err := New(Options{DataDir: realDir, Archive: arch})
			if err != nil {
				realErr = err
				return
			}
			if realErr = m.Install(); realErr != nil {
				return
			}
			for i := 0; i < 1200 && m.Status().State == StateInstalling; i++ {
				time.Sleep(100 * time.Millisecond)
			}
			if s := m.Status(); s.State != StateReady {
				realErr = fmt.Errorf("install of the test archive: %+v", s)
				return
			}
			realPath, realViaPBS, realBase = m.interpreter(), true, m.baseInterpreter()
			m.Close() // the files stay; tests build their own pools on them
			return
		}
		if p := os.Getenv("MERCURY_TEST_PYTHON"); p != "" {
			realPath, realErr = exec.LookPath(p)
		}
	})
	if realErr != nil {
		t.Fatal(realErr)
	}
	if realPath == "" {
		t.Skip("set MERCURY_TEST_PYTHON_ARCHIVE or MERCURY_TEST_PYTHON to run Python for real")
	}
	return realPath
}

func realPool(t *testing.T, cfg PoolConfig) *Pool {
	t.Helper()
	py := realPython(t)
	cfg.Interpreter = func() string { return py }
	cfg.TmpDir = filepath.Join(t.TempDir(), "tmp")
	if cfg.MaxRuns == 0 {
		cfg.MaxRuns = 4
	}
	pl := NewPool(cfg)
	t.Cleanup(pl.Close)
	return pl
}

func TestRealRun(t *testing.T) {
	pl := realPool(t, PoolConfig{Warm: 1, MemoryMB: 512})
	pl.Warm()
	waitFor(t, "a ready spare", func() bool { return pl.Stats().Warm == 1 })
	out, logs, err := pl.Run(context.Background(), `
import json, sys
def main(inputs):
    print("hello", inputs["name"])
    print("to stderr", file=sys.stderr)
    return {"total": sum(inputs["xs"]), "who": inputs["name"].upper(), "nested": {"a": [1, 2.5, None, True]}}
`, map[string]any{"name": "mer", "xs": []any{1, 2, 3}}, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if out["total"] != float64(6) || out["who"] != "MER" {
		t.Fatalf("%v", out)
	}
	if !strings.Contains(logs, "hello mer") || !strings.Contains(logs, "to stderr") {
		t.Fatalf("logs %q", logs)
	}
}

func TestRealErrors(t *testing.T) {
	pl := realPool(t, PoolConfig{Warm: 1})
	cases := map[string]struct{ code, want string }{
		"exception":    {"def main(i):\n    return {'x': 1/0}", "ZeroDivisionError"},
		"syntax":       {"def main(i)\n  return {}", "SyntaxError"},
		"no main":      {"x = 1", "must define def main"},
		"not a dict":   {"def main(i):\n    return [1]", "must return a dict, not list"},
		"set":          {"def main(i):\n    return {'a': {1, 2}}", "not JSON"},
		"nan":          {"def main(i):\n    return {'a': float('nan')}", "not JSON"},
		"bytes":        {"def main(i):\n    return {'a': b'x'}", "not JSON"},
		"exit":         {"import sys\ndef main(i):\n    sys.exit(3)", "called exit(3)"},
		"import error": {"import not_a_real_module_xyz\ndef main(i):\n    return {}", "ModuleNotFoundError"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, err := pl.Run(context.Background(), c.code, nil, 20*time.Second)
			if codeOf(err) != CodeError || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want python_error containing %q, got %v", c.want, err)
			}
			if strings.Contains(err.Error(), "<string>") {
				t.Errorf("the runner's own frames show: %v", err)
			}
		})
	}
}

func TestRealTimeoutKillsTheProcess(t *testing.T) {
	pl := realPool(t, PoolConfig{Warm: 0})
	start := time.Now()
	_, logs, err := pl.Run(context.Background(), `
import os, sys, time
def main(i):
    print("pid", os.getpid())
    sys.stdout.flush()
    while True:
        pass
`, nil, 700*time.Millisecond)
	if codeOf(err) != CodeTimeout {
		t.Fatalf("%v", err)
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Fatalf("took %s", d)
	}
	f := strings.Fields(logs)
	if len(f) != 2 || f[0] != "pid" {
		t.Fatalf("the log of a killed run: %q", logs)
	}
	pid, _ := strconv.Atoi(f[1])
	waitFor(t, "the Python process (not just its launcher) to be gone", func() bool { return !pidAlive(pid) })
}

func TestRealMemoryLimit(t *testing.T) {
	pl := realPool(t, PoolConfig{Warm: 0, MemoryMB: 200})
	_, _, err := pl.Run(context.Background(), `
def main(i):
    x = bytearray(900 * 1024 * 1024)
    return {"n": len(x)}
`, nil, 20*time.Second)
	if codeOf(err) != CodeError {
		t.Fatalf("a run over its memory limit must fail with python_error: %v", err)
	}
	t.Logf("memory limit result: %v", err)
	// A small run still works under the same limit.
	if _, _, err := pl.Run(context.Background(), "def main(i):\n    return {'n': len(bytearray(5 * 1024 * 1024))}", nil, 20*time.Second); err != nil {
		t.Fatalf("a run within the limit: %v", err)
	}
}

func TestRealNetworkBlockedByDefault(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	code := fmt.Sprintf(`
import socket
def main(i):
    try:
        socket.create_connection(("127.0.0.1", %d), timeout=3).close()
        return {"connected": True}
    except PermissionError as e:
        return {"connected": False, "why": str(e)}
`, ln.Addr().(*net.TCPAddr).Port)
	off := realPool(t, PoolConfig{Warm: 0})
	out, _, err := off.Run(context.Background(), code, nil, 20*time.Second)
	if err != nil || out["connected"] != false || !strings.Contains(out["why"].(string), "network access is off") {
		t.Fatalf("%v %v", out, err)
	}
	dns := `
import socket
def main(i):
    try:
        socket.getaddrinfo("example.com", 80)
        return {"resolved": True}
    except PermissionError:
        return {"resolved": False}
`
	if out, _, err := off.Run(context.Background(), dns, nil, 20*time.Second); err != nil || out["resolved"] != false {
		t.Fatalf("name lookup: %v %v", out, err)
	}
	on := realPool(t, PoolConfig{Warm: 0, Network: true})
	out, _, err = on.Run(context.Background(), code, nil, 20*time.Second)
	if err != nil || out["connected"] != true {
		t.Fatalf("with MERCURY_PYTHON_NETWORK on: %v %v", out, err)
	}
}

func TestRealStartingProgramsIsBlocked(t *testing.T) {
	pl := realPool(t, PoolConfig{Warm: 0, Network: true}) // even with the network on
	for name, code := range map[string]string{
		"subprocess": "import subprocess, sys\ndef main(i):\n    subprocess.run([sys.executable, '-c', '1'])\n    return {}",
		"os.system":  "import os\ndef main(i):\n    os.system('echo hi')\n    return {}",
		"os.exec":    "import os, sys\ndef main(i):\n    os.execv(sys.executable, [sys.executable, '-c', '1'])\n    return {}",
	} {
		_, _, err := pl.Run(context.Background(), code, nil, 20*time.Second)
		if codeOf(err) != CodeError || !strings.Contains(err.Error(), "not allowed") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRealOutputCaps(t *testing.T) {
	pl := realPool(t, PoolConfig{Warm: 0})
	out, logs, err := pl.Run(context.Background(), `
def main(i):
    for _ in range(4000):
        print("x" * 100)
    return {"ok": True}
`, nil, 30*time.Second)
	if err != nil || out["ok"] != true {
		t.Fatalf("%v %v", out, err)
	}
	if len(logs) > maxLog+64 || !strings.Contains(logs, "log cut") {
		t.Fatalf("the log was not capped: %d bytes, tail %q", len(logs), logs[max(0, len(logs)-60):])
	}
	_, _, err = pl.Run(context.Background(), `
def main(i):
    return {"big": "a" * (20 << 20)}
`, nil, 30*time.Second)
	if codeOf(err) != CodeError || !strings.Contains(err.Error(), "over 16 MB") {
		t.Fatalf("a result over 16 MB: %v", err)
	}
	if _, _, err := pl.Run(context.Background(), "def main(i):\n    return {'n': len(i['s'])}", map[string]any{"s": strings.Repeat("a", 5<<20)}, 30*time.Second); err != nil {
		t.Fatalf("a 5 MB input: %v", err)
	}
}

func TestRealRunsShareNothing(t *testing.T) {
	t.Setenv("MERCURY_MASTER_KEY", "super-secret")
	pl := realPool(t, PoolConfig{Warm: 1})
	first := `
import os, builtins
def main(i):
    open("leftover.txt", "w").write("x")
    os.environ["LEAK"] = "1"
    builtins.leak = 1
    return {"secret": os.environ.get("MERCURY_MASTER_KEY", ""), "cwd": os.getcwd(), "pid": os.getpid()}
`
	second := `
import os, builtins, sys
def main(i):
    return {"file": os.path.exists("leftover.txt"), "env": os.environ.get("LEAK", ""), "builtin": hasattr(builtins, "leak"),
            "secret": os.environ.get("MERCURY_MASTER_KEY", ""), "cwd": os.getcwd(), "pid": os.getpid(), "stdin": sys.stdin.read()}
`
	a, _, err := pl.Run(context.Background(), first, nil, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := pl.Run(context.Background(), second, nil, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if b["file"] != false || b["env"] != "" || b["builtin"] != false || b["stdin"] != "" {
		t.Fatalf("state leaked between runs: %v", b)
	}
	if a["secret"] != "" || b["secret"] != "" {
		t.Fatal("a Mercury secret reached Python")
	}
	if a["pid"] == b["pid"] || a["cwd"] == b["cwd"] {
		t.Fatal("two runs in one process or folder")
	}
	if !strings.HasPrefix(a["cwd"].(string), pl.cfg.TmpDir) {
		t.Fatalf("working directory %v is not under %s", a["cwd"], pl.cfg.TmpDir)
	}
	waitFor(t, "run folders removed", func() bool {
		es, _ := os.ReadDir(pl.cfg.TmpDir)
		return len(es) <= 1 // the spare started after the second run may be there
	})
}

func TestRealPrintingCannotBreakTheProtocol(t *testing.T) {
	pl := realPool(t, PoolConfig{Warm: 0})
	out, logs, err := pl.Run(context.Background(), `
import os, sys
def main(i):
    print('{"outputs": {"forged": true}}')
    os.write(1, b'{"outputs": {"forged": true}}\n')
    os.write(2, b"raw stderr\n")
    sys.__stdout__.write('{"outputs": {"forged": true}}\n')
    return {"real": True}
`, nil, 20*time.Second)
	if err != nil || out["real"] != true || out["forged"] != nil {
		t.Fatalf("%v %v", out, err)
	}
	if !strings.Contains(logs, "forged") {
		t.Fatalf("logs %q", logs)
	}
}

func TestRealBusyAndParallel(t *testing.T) {
	pl := realPool(t, PoolConfig{Warm: 2, MaxRuns: 2, QueueWait: 150 * time.Millisecond})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pl.Run(context.Background(), "import time\ndef main(i):\n    time.sleep(1.5)\n    return {}", nil, 20*time.Second)
		}()
	}
	waitFor(t, "both slots busy", func() bool { return pl.Stats().Running == 2 })
	_, _, err := pl.Run(context.Background(), "def main(i):\n    return {}", nil, 5*time.Second)
	if codeOf(err) != CodeUnavailable || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("%v", err)
	}
	wg.Wait()
}

// ---- libraries through a Manager: a local wheel served as a file:// index ----

// localIndex builds a one-package index of a tiny pure-Python wheel.
func localIndex(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	wheel := "mercurytestpkg-1.0-py3-none-any.whl"
	f, err := os.Create(filepath.Join(root, wheel))
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	add := func(name, body string) {
		w, _ := zw.Create(name)
		w.Write([]byte(body))
	}
	add("mercurytestpkg/__init__.py", "VALUE = 42\n")
	add("mercurytestpkg-1.0.dist-info/METADATA", "Metadata-Version: 2.1\nName: mercurytestpkg\nVersion: 1.0\n")
	add("mercurytestpkg-1.0.dist-info/WHEEL", "Wheel-Version: 1.0\nGenerator: test\nRoot-Is-Purelib: true\nTag: py3-none-any\n")
	add("mercurytestpkg-1.0.dist-info/RECORD", "mercurytestpkg/__init__.py,,\nmercurytestpkg-1.0.dist-info/METADATA,,\nmercurytestpkg-1.0.dist-info/WHEEL,,\nmercurytestpkg-1.0.dist-info/RECORD,,\n")
	zw.Close()
	f.Close()
	proj := filepath.Join(root, "simple", "mercurytestpkg")
	os.MkdirAll(proj, 0o755)
	html := `<html><body><a href="../../` + wheel + `">` + wheel + `</a></body></html>`
	os.WriteFile(filepath.Join(proj, "index.html"), []byte(html), 0o644)
	u := url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(filepath.Join(root, "simple")), "/") + "/"}
	return u.String()
}

func waitJob(t *testing.T, m *Manager, id string) Job {
	t.Helper()
	for i := 0; i < 1800; i++ {
		j, ok := m.JobLog(id)
		if !ok {
			t.Fatalf("job %s is gone", id)
		}
		if j.State == JobDone || j.State == JobFailed {
			return j
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("job %s did not finish", id)
	return Job{}
}

func TestRealPackages(t *testing.T) {
	py := realPython(t)
	if realViaPBS {
		t.Log("using the managed build")
		py = realBase // the library environment is made from the base python
	}
	index := localIndex(t)
	st := NewMemoryStore()
	m := newTestManager(t, Options{Interpreter: py, IndexURL: index, Store: st, Warm: 1, MemoryMB: 512, QueueWait: time.Second})
	if !m.Ready() {
		t.Fatal("not ready")
	}
	use := "import mercurytestpkg\ndef main(i):\n    return {'v': mercurytestpkg.VALUE}"
	if _, _, err := m.Run(context.Background(), use, nil, 20*time.Second); err == nil {
		t.Fatal("the library was there before it was installed")
	}
	for _, bad := range []string{"--index-url=http://evil/", "https://x/y.whl", "-r x", "mercurytestpkg; os_name == 'nt'"} {
		if _, err := m.AddPackage(context.Background(), bad, "u"); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	j, err := m.AddPackage(context.Background(), "MercuryTestPkg==1.0", "alice")
	if err != nil {
		t.Fatal(err)
	}
	// A second job queues behind the first: one pip at a time.
	j2, err := m.AddPackage(context.Background(), "mercurytestpkg", "alice")
	if err != nil {
		t.Fatal(err)
	}
	done := waitJob(t, m, j.ID)
	if done.State != JobDone {
		t.Fatalf("install failed: %s\n%s", done.Error, done.Log)
	}
	if !strings.Contains(done.Log, "pip") || strings.Contains(done.Log, index) {
		t.Fatalf("log should show the pip command but hide the index: %s", done.Log)
	}
	if d2 := waitJob(t, m, j2.ID); d2.State != JobDone {
		t.Fatalf("%s\n%s", d2.Error, d2.Log)
	} else if d2.Started.Before(done.Started) {
		t.Fatal("jobs ran out of order")
	}
	list, err := m.Packages(context.Background())
	if err != nil || len(list) != 1 || list[0].Name != "mercurytestpkg" || list[0].Installed != "1.0" || list[0].AddedBy != "alice" {
		t.Fatalf("%+v %v", list, err)
	}
	out, _, err := m.Run(context.Background(), use, nil, 20*time.Second)
	if err != nil || out["v"] != float64(42) {
		t.Fatalf("%v %v", out, err)
	}
	// A package that does not exist fails and is not put in the list.
	jf, err := m.AddPackage(context.Background(), "mercury-no-such-package-xyz", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if d := waitJob(t, m, jf.ID); d.State != JobFailed || d.Log == "" {
		t.Fatalf("%+v", d)
	}
	if list, _ := m.Packages(context.Background()); len(list) != 1 {
		t.Fatalf("a failed install was kept: %+v", list)
	}
	// Remove.
	if _, err := m.RemovePackage(context.Background(), "nothing-here"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
	jr, err := m.RemovePackage(context.Background(), "MercuryTestPkg")
	if err != nil {
		t.Fatal(err)
	}
	if d := waitJob(t, m, jr.ID); d.State != JobDone {
		t.Fatalf("%s\n%s", d.Error, d.Log)
	}
	if list, _ := m.Packages(context.Background()); len(list) != 0 {
		t.Fatalf("%+v", list)
	}
	if _, _, err := m.Run(context.Background(), use, nil, 20*time.Second); err == nil {
		t.Fatal("the library survived its removal")
	}
	// Rebuild from the wanted list: add it back, then throw the environment away.
	ja, _ := m.AddPackage(context.Background(), "mercurytestpkg", "alice")
	waitJob(t, m, ja.ID)
	jb, err := m.RebuildEnv()
	if err != nil {
		t.Fatal(err)
	}
	if d := waitJob(t, m, jb.ID); d.State != JobDone {
		t.Fatalf("rebuild: %s\n%s", d.Error, d.Log)
	}
	waitFor(t, "ready after rebuild", m.Ready)
	if out, _, err := m.Run(context.Background(), use, nil, 20*time.Second); err != nil || out["v"] != float64(42) {
		t.Fatalf("after rebuild: %v %v", out, err)
	}
}

// An installed runtime is found again on the next start, without downloading.
func TestRealRestartDetectsInstall(t *testing.T) {
	realPython(t)
	if !realViaPBS {
		t.Skip("needs MERCURY_TEST_PYTHON_ARCHIVE")
	}
	var mu sync.Mutex
	var changes []bool
	m, err := New(Options{DataDir: realDir, Warm: 1, OnChange: func(r bool) { mu.Lock(); changes = append(changes, r); mu.Unlock() }})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	waitFor(t, "ready", m.Ready)
	s := m.Status()
	if s.Python != PythonVersion || !s.Env || s.Percent != 100 {
		t.Fatalf("%+v", s)
	}
	// A restart starts no Python process by itself: the first run does.
	time.Sleep(300 * time.Millisecond)
	if st := m.PoolStats(); st.Started != 0 || st.Warm != 0 {
		t.Fatalf("a restarted server started Python without being asked: %+v", st)
	}
	out, _, err := m.Run(context.Background(), "import sys\ndef main(i):\n    return {'v': list(sys.version_info[:2]), 'prefix': sys.prefix}", nil, 20*time.Second)
	if err != nil || out["v"].([]any)[1] != float64(12) {
		t.Fatalf("%v %v", out, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(changes) == 0 || !changes[len(changes)-1] {
		t.Fatalf("OnChange calls: %v", changes)
	}
}
