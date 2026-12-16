package httpapi

import (
	"bytes"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"testing"

	"mercury/internal/jobs"
	"mercury/internal/library"
)

func newLibraryEnv(t *testing.T) *env { return newLibraryEnvWith(t) }

// newLibraryEnvWith is newLibraryEnv with more changes to the deps.
func newLibraryEnvWith(t *testing.T, more ...func(*Deps)) *env {
	t.Helper()
	dir := t.TempDir()
	return newEnv(t, func(d *Deps) {
		for _, m := range more {
			m(d)
		}
		q := jobs.NewQueue(d.DB, slog.New(slog.DiscardHandler)) // not run: documents stay queued
		d.Library = library.New(d.DB, d.Identity, d.Studio, q, library.Options{FilesDir: filepath.Join(dir, "files"),
			Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if d.Billing != nil {
			d.Library.SetGate(d.Billing.Check) // as cmd/mercury wires it
		}
	})
}

// uploadRequest builds a document upload without sending it.
func uploadRequest(t *testing.T, e *env, path, token, name, text string) *http.Request {
	t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	fw, _ := mw.CreateFormFile("file", name)
	fw.Write([]byte(text))
	mw.Close()
	req, _ := http.NewRequest("POST", e.srv.URL+path, &b)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

func (e *env) uploadFile(t *testing.T, path, token, name, text string) map[string]any {
	t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	fw, _ := mw.CreateFormFile("file", name)
	fw.Write([]byte(text))
	mw.Close()
	req, _ := http.NewRequest("POST", e.srv.URL+path, &b)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	decodeBody(resp.Body, &out)
	if resp.StatusCode != 201 {
		t.Fatalf("upload: %d %v", resp.StatusCode, out)
	}
	return out
}

func TestDocumentMetadataOverHTTP(t *testing.T) {
	e := newLibraryEnv(t)
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	owner := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", owner, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	viewer := e.member(t, owner, orbit, "vic@example.com", "viewer")
	editor := e.member(t, owner, orbit, "ed@example.com", "editor")

	resp, lib := e.do(t, "POST", orbit+"/libraries", owner, map[string]any{"name": "Справка"})
	if resp.StatusCode != 201 {
		t.Fatalf("create library: %d %v", resp.StatusCode, lib)
	}
	libPath := orbit + "/libraries/" + lib["id"].(string)
	doc := e.uploadFile(t, libPath+"/documents", owner, "hr.txt", "Отпуск 28 дней.")
	docPath := libPath + "/documents/" + doc["id"].(string)
	if m, ok := doc["metadata"].(map[string]any); !ok || len(m) != 0 {
		t.Fatalf("new document metadata %v", doc["metadata"])
	}

	meta := map[string]any{"metadata": map[string]any{"dept": "hr", "year": 2024, "public": true}}
	if resp, body := e.do(t, "PATCH", docPath, viewer, meta); resp.StatusCode != 403 {
		t.Fatalf("viewer patch: %d %v", resp.StatusCode, body)
	}
	resp, body := e.do(t, "PATCH", docPath, editor, meta)
	if resp.StatusCode != 200 {
		t.Fatalf("editor patch: %d %v", resp.StatusCode, body)
	}
	m := body["metadata"].(map[string]any)
	if m["dept"] != "hr" || m["year"] != 2024.0 || m["public"] != true {
		t.Fatalf("metadata %v", m)
	}
	resp, body = e.do(t, "PATCH", docPath, editor, map[string]any{"metadata": map[string]any{"Bad Key": 1}})
	if resp.StatusCode != 422 || body["error"].(map[string]any)["field"] != "metadata" {
		t.Fatalf("bad key: %d %v", resp.StatusCode, body)
	}
	resp, body = e.do(t, "PATCH", docPath, editor, map[string]any{"metadata": map[string]any{"x": []int{1}}})
	if resp.StatusCode != 422 || body["error"].(map[string]any)["field"] != "metadata.x" {
		t.Fatalf("bad value: %d %v", resp.StatusCode, body)
	}

	resp, body = e.do(t, "GET", docPath, viewer, nil)
	if resp.StatusCode != 200 || body["metadata"].(map[string]any)["dept"] != "hr" {
		t.Fatalf("get: %d %v", resp.StatusCode, body)
	}
	resp, body = e.do(t, "GET", libPath+"/documents", viewer, nil)
	if resp.StatusCode != 200 || body["data"].([]any)[0].(map[string]any)["metadata"].(map[string]any)["year"] != 2024.0 {
		t.Fatalf("list: %d %v", resp.StatusCode, body)
	}

	resp, body = e.do(t, "GET", libPath+"/metadata-keys", viewer, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("keys: %d %v", resp.StatusCode, body)
	}
	keys := map[string]map[string]any{}
	for _, k := range body["data"].([]any) {
		km := k.(map[string]any)
		keys[km["key"].(string)] = km
	}
	if keys["dept"]["type"] != "string" || keys["year"]["type"] != "number" || keys["public"]["type"] != "boolean" ||
		keys["document_name"]["builtin"] != true || keys["dept"]["count"] != 1.0 {
		t.Fatalf("keys %v", keys)
	}

	// The search sandbox takes a filter and reports a bad one as validation.
	resp, body = e.do(t, "POST", libPath+"/search", viewer, map[string]any{"query": "отпуск",
		"filter": map[string]any{"all": []any{map[string]any{"key": "dept", "op": "between", "value": "x"}}}})
	if resp.StatusCode != 422 || body["error"].(map[string]any)["field"] != "filter.all.0.op" {
		t.Fatalf("bad filter: %d %v", resp.StatusCode, body)
	}
	resp, body = e.do(t, "POST", libPath+"/search", viewer, map[string]any{"query": "отпуск",
		"filter": map[string]any{"all": []any{map[string]any{"key": "dept", "op": "eq", "value": "hr"}}}})
	if resp.StatusCode != 200 {
		t.Fatalf("filtered search: %d %v", resp.StatusCode, body)
	}

	// Rerank settings are validated on save.
	resp, body = e.do(t, "PUT", libPath, owner, map[string]any{"name": "Справка",
		"search": map[string]any{"mode": "keyword", "top_k": 5, "rerank": map[string]any{"mode": "llm", "credential_id": "nope", "model": "m"}}})
	if resp.StatusCode != 422 || body["error"].(map[string]any)["field"] != "rerank.credential_id" {
		t.Fatalf("rerank credential: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "GET", libPath+"/documents/nope", viewer, nil); resp.StatusCode != 404 {
		t.Fatalf("missing doc: %d %v", resp.StatusCode, body)
	}
}
