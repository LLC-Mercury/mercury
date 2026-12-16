package httpapi

import (
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"mercury/internal/billing"
	"mercury/internal/pyruntime"
)

// pyEnv is a server with an operator (ops@example.com) and a Python manager
// that has nothing installed; its archive does not exist, so an install
// fails at once instead of downloading.
func pyEnv(t *testing.T) (*env, *pyruntime.Manager) {
	t.Helper()
	var m *pyruntime.Manager
	e := newEnv(t, func(d *Deps) {
		d.Billing = billing.New(d.DB, nil, billing.Options{OperatorEmails: []string{"ops@example.com"}})
		var err error
		m, err = pyruntime.New(pyruntime.Options{DataDir: t.TempDir(), Archive: filepath.Join(t.TempDir(), "missing.tar.gz"),
			Store: pyruntime.NewDBStore(d.DB), Warm: 0})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(m.Close)
		d.Python = m
	})
	return e, m
}

func TestPythonRoutesAreOperatorOnly(t *testing.T) {
	e, _ := pyEnv(t)
	member, _ := e.signUp(t, "ann@example.com")
	ops, _ := e.signUp(t, "ops@example.com")
	routes := []struct{ method, path string }{
		{"GET", pyBase}, {"POST", pyBase + "/install"}, {"GET", pyBase + "/pool"}, {"GET", pyBase + "/packages"},
		{"POST", pyBase + "/packages"}, {"POST", pyBase + "/packages/rebuild"}, {"DELETE", pyBase + "/packages/numpy"},
		{"GET", pyBase + "/jobs"}, {"GET", pyBase + "/jobs/1"},
	}
	for _, r := range routes {
		var body any
		if r.method == "POST" {
			body = map[string]string{"spec": "numpy"}
		}
		if resp, _ := e.do(t, r.method, r.path, "", body); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s without a token: %d", r.method, r.path, resp.StatusCode)
		}
		resp, b := e.do(t, r.method, r.path, member, body)
		if resp.StatusCode != http.StatusForbidden || errBody(b)["code"] != "operator_only" {
			t.Errorf("%s %s as a member: %d %v", r.method, r.path, resp.StatusCode, b)
		}
		if resp, _ := e.do(t, r.method, r.path, ops, body); resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
			t.Errorf("%s %s as the operator: %d", r.method, r.path, resp.StatusCode)
		}
	}
}

func TestPythonStatusInstallAndMeta(t *testing.T) {
	e, m := pyEnv(t)
	ops, _ := e.signUp(t, "ops@example.com")
	if _, meta := e.do(t, "GET", "/api/v1/meta", "", nil); meta["python"] != false {
		t.Fatalf("meta before: %v", meta)
	}
	resp, st := e.do(t, "GET", pyBase, ops, nil)
	rt, _ := st["runtime"].(map[string]any)
	if resp.StatusCode != 200 || st["backend"] != "managed" || rt["state"] != "not_installed" || rt["release"] != pyruntime.Release {
		t.Fatalf("%d %v", resp.StatusCode, st)
	}
	if pool, _ := st["pool"].(map[string]any); pool["max_runs"] == nil || pool["warm"] != float64(0) {
		t.Fatalf("pool %v", st["pool"])
	}
	// Starting the install answers at once; the background work then fails (no archive).
	resp, b := e.do(t, "POST", pyBase+"/install", ops, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("install: %d %v", resp.StatusCode, b)
	}
	for i := 0; i < 200 && m.Status().State != pyruntime.StateFailed; i++ {
		time.Sleep(25 * time.Millisecond)
	}
	_, st = e.do(t, "GET", pyBase, ops, nil)
	if rt := st["runtime"].(map[string]any); rt["state"] != "failed" || rt["error"] == "" {
		t.Fatalf("%v", st)
	}
	var n int
	if err := e.db.R.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'python.install' AND orbit_id IS NULL AND actor_id IS NOT NULL`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("audit rows %d %v", n, err)
	}
	if _, meta := e.do(t, "GET", "/api/v1/meta", "", nil); meta["python"] != false {
		t.Fatalf("meta after a failed install: %v", meta)
	}
}

func TestPythonPackageValidationAndNotReady(t *testing.T) {
	e, _ := pyEnv(t)
	ops, _ := e.signUp(t, "ops@example.com")
	for _, spec := range []string{"", "--index-url=http://x", "https://x/y.whl", "pkg; os_name=='nt'", "./local"} {
		resp, b := e.do(t, "POST", pyBase+"/packages", ops, map[string]string{"spec": spec})
		if resp.StatusCode != http.StatusUnprocessableEntity || errBody(b)["code"] != "validation" {
			t.Errorf("%q: %d %v", spec, resp.StatusCode, b)
		}
	}
	resp, b := e.do(t, "POST", pyBase+"/packages", ops, map[string]string{"spec": "numpy>=1.26"})
	if resp.StatusCode != http.StatusConflict || errBody(b)["code"] != "python_not_ready" {
		t.Fatalf("%d %v", resp.StatusCode, b)
	}
	resp, b = e.do(t, "DELETE", pyBase+"/packages/numpy", ops, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("%d %v", resp.StatusCode, b)
	}
	resp, b = e.do(t, "GET", pyBase+"/packages", ops, nil)
	if resp.StatusCode != 200 || len(b["data"].([]any)) != 0 {
		t.Fatalf("%d %v", resp.StatusCode, b)
	}
	if resp, _ = e.do(t, "GET", pyBase+"/jobs/nope", ops, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("%d", resp.StatusCode)
	}
}

// With a runtime that is ready (a system Python from MERCURY_TEST_PYTHON) a
// package job runs and its log can be read; pip has no index to reach, so it fails.
func TestPythonPackageJobLog(t *testing.T) {
	name := os.Getenv("MERCURY_TEST_PYTHON")
	if name == "" {
		t.Skip("set MERCURY_TEST_PYTHON")
	}
	py, err := exec.LookPath(name)
	if err != nil {
		t.Fatal(err)
	}
	var m *pyruntime.Manager
	e := newEnv(t, func(d *Deps) {
		d.Billing = billing.New(d.DB, nil, billing.Options{OperatorEmails: []string{"ops@example.com"}})
		var err error
		m, err = pyruntime.New(pyruntime.Options{DataDir: t.TempDir(), Interpreter: py, Store: pyruntime.NewDBStore(d.DB),
			IndexURL: (&url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(t.TempDir()) + "/"}).String()}) // an index with nothing in it
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(m.Close)
		d.Python = m
	})
	ops, _ := e.signUp(t, "ops@example.com")
	if _, meta := e.do(t, "GET", "/api/v1/meta", "", nil); meta["python"] != true {
		t.Fatalf("meta: %v", meta)
	}
	resp, b := e.do(t, "POST", pyBase+"/packages", ops, map[string]string{"spec": "Some_Pkg==1.0"})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("%d %v", resp.StatusCode, b)
	}
	job := b["job"].(map[string]any)
	id := job["id"].(string)
	var last map[string]any
	for i := 0; i < 600; i++ {
		_, last = e.do(t, "GET", pyBase+"/jobs/"+id, ops, nil)
		if last["state"] == "failed" || last["state"] == "done" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Logf("job log: %v", last["log"])
	if last["state"] != "failed" || last["log"] == "" || last["spec"] != "Some_Pkg==1.0" {
		t.Fatalf("%v", last)
	}
	_, list := e.do(t, "GET", pyBase+"/jobs", ops, nil)
	if jobs := list["data"].([]any); len(jobs) != 1 || jobs[0].(map[string]any)["log"] != nil {
		t.Fatalf("the job list carries logs: %v", list)
	}
	// A failed install is not in the wanted list, and the change was audited.
	_, pk := e.do(t, "GET", pyBase+"/packages", ops, nil)
	if len(pk["data"].([]any)) != 0 {
		t.Fatalf("%v", pk)
	}
	var n int
	e.db.R.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'python.package_add' AND target = 'Some_Pkg==1.0'`).Scan(&n)
	if n != 1 {
		t.Fatalf("audit rows %d", n)
	}
}

// The console shows the operator area (plans, Python) from the account in the
// sign-in answer, so that answer must say who is an operator.
func TestSessionTellsWhoIsOperator(t *testing.T) {
	e, _ := pyEnv(t)
	for email, want := range map[string]any{"ops@example.com": true, "ann@example.com": nil} {
		_, reg := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": email, "password": "correct horse", "name": "N"})
		if acc, _ := reg["account"].(map[string]any); acc == nil || acc["operator"] != want || acc["email"] != email {
			t.Errorf("register %s: %v", email, reg["account"])
		}
		_, login := e.do(t, "POST", "/api/v1/auth/login", "", map[string]string{"email": email, "password": "correct horse"})
		if acc, _ := login["account"].(map[string]any); acc == nil || acc["operator"] != want {
			t.Errorf("login %s: %v", email, login["account"])
		}
	}
}
