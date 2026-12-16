package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Console deep links are client-side routes: they get the app shell, while a
// missing file with an extension is a plain 404.
func TestConsoleDeepLinksServeTheShell(t *testing.T) {
	h := Handler()
	shell := httptest.NewRecorder()
	h.ServeHTTP(shell, httptest.NewRequest("GET", "/", nil))
	if shell.Code != http.StatusOK {
		t.Fatalf("/ = %d", shell.Code)
	}
	for _, p := range []string{
		"/account", "/operator", "/o/x", "/o/x/flows", "/o/x/flows/f1",
		"/o/x/flows/f1/runs", "/o/x/flows/f1/runs/r1", "/o/x/assistants/a1/access", "/o/x/libraries/l1",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Errorf("%s = %d %q", p, rec.Code, rec.Header().Get("Content-Type"))
		}
		if rec.Body.String() != shell.Body.String() {
			t.Errorf("%s did not serve index.html", p)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/o/x/missing.js", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing asset = %d, want 404", rec.Code)
	}
}
