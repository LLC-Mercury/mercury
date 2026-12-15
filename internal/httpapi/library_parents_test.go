package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"mercury/internal/jobs"
	"mercury/internal/library"
	"mercury/internal/llm"
)

// noModels serves libraries that search by words only.
type noModels struct{}

func (noModels) Embedder(context.Context, string, string) (llm.Embedder, error) {
	return nil, errors.New("no models")
}
func (noModels) CheckBudget(context.Context, string) error { return nil }
func (noModels) ChargeEmbedding(context.Context, string, string, string, string, int) error {
	return nil
}
func (noModels) Provider(context.Context, string, string) (llm.Provider, error) {
	return nil, errors.New("no models")
}
func (noModels) ChargeLibrary(context.Context, string, string, string, string, llm.Usage) error {
	return nil
}

func (e *env) uploadCSV(t *testing.T, path, token, csv string) (*http.Response, map[string]any) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "faq.csv")
	io.WriteString(fw, csv)
	mw.Close()
	req, _ := http.NewRequest("POST", e.srv.URL+path, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func TestLibraryParentsAndQAImportOverHTTP(t *testing.T) {
	e := newEnv(t, func(d *Deps) {
		q := jobs.NewQueue(d.DB, slog.New(slog.DiscardHandler))
		d.Library = library.New(d.DB, d.Identity, noModels{}, q, library.Options{FilesDir: filepath.Join(t.TempDir(), "files"), MaxUpload: 1 << 20})
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go q.Run(ctx, 1)
	})
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	ann := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", ann, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	viewer := e.member(t, ann, orbit, "vi@example.com", "viewer")
	editor := e.member(t, ann, orbit, "ed@example.com", "editor")

	resp, lib := e.do(t, "POST", orbit+"/libraries", editor, map[string]any{"name": "FAQ", "chunks": map[string]any{"mode": "parent_child"}})
	if resp.StatusCode != 201 {
		t.Fatalf("create: %d %v", resp.StatusCode, lib)
	}
	chunks := lib["chunks"].(map[string]any)
	if chunks["mode"] != "parent_child" || chunks["parent"].(map[string]any)["max_tokens"] != 1500.0 || chunks["qa"] != nil {
		t.Fatalf("chunks: %v", chunks)
	}
	libPath := orbit + "/libraries/" + lib["id"].(string)
	csv := "question,answer\nКак вернуть товар?,Через форму.\n"

	if resp, _ := e.uploadCSV(t, libPath+"/qa-import", viewer, csv); resp.StatusCode != 403 {
		t.Fatalf("viewer import: %d", resp.StatusCode)
	}
	if resp, body := e.uploadCSV(t, libPath+"/qa-import", editor, "question,answer\nКак?,\n"); resp.StatusCode != 422 {
		t.Fatalf("empty answer: %d %v", resp.StatusCode, body)
	}
	resp, doc := e.uploadCSV(t, libPath+"/qa-import", editor, csv)
	if resp.StatusCode != 201 {
		t.Fatalf("import: %d %v", resp.StatusCode, doc)
	}
	docPath := libPath + "/documents/" + doc["id"].(string)
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, d := e.do(t, "GET", libPath+"/documents", viewer, nil)
		if st := d["data"].([]any)[0].(map[string]any)["status"]; st == "ready" {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("import not indexed: %v", st)
		}
		time.Sleep(20 * time.Millisecond)
	}

	resp, parents := e.do(t, "GET", docPath+"/parents?limit=5", viewer, nil)
	if resp.StatusCode != 200 || parents["total"] != 1.0 {
		t.Fatalf("parents: %d %v", resp.StatusCode, parents)
	}
	p := parents["data"].([]any)[0].(map[string]any)
	if p["content"] != "Вопрос: Как вернуть товар?\nОтвет: Через форму." || p["children"] != 1.0 {
		t.Fatalf("parent: %v", p)
	}
	_, passages := e.do(t, "GET", docPath+"/passages", viewer, nil)
	if pp := passages["data"].([]any)[0].(map[string]any); pp["parent_id"] != p["id"] {
		t.Fatalf("passage: %v", pp)
	}
	parentPath := docPath + "/parents/" + jsonNumber(p["id"])
	if resp, _ := e.do(t, "PATCH", parentPath, viewer, map[string]string{"content": "x"}); resp.StatusCode != 403 {
		t.Fatalf("viewer edit: %d", resp.StatusCode)
	}
	if resp, body := e.do(t, "PATCH", parentPath, editor, map[string]string{"content": "Новый ответ"}); resp.StatusCode != 200 || body["content"] != "Новый ответ" {
		t.Fatalf("editor edit: %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, "PATCH", docPath+"/parents/999", editor, map[string]string{"content": "x"}); resp.StatusCode != 404 {
		t.Fatalf("missing parent: %d", resp.StatusCode)
	}
	resp, found := e.do(t, "POST", libPath+"/search", viewer, map[string]string{"query": "вернуть товар"})
	hit := found["hits"].([]any)[0].(map[string]any)
	if resp.StatusCode != 200 || hit["content"] != "Новый ответ" || hit["match"] != "Как вернуть товар?" {
		t.Fatalf("search: %d %v", resp.StatusCode, found)
	}
	// A Q&A library needs a chat model.
	if resp, body := e.do(t, "PUT", libPath, editor, map[string]any{"name": "FAQ", "chunks": map[string]any{"mode": "qa"}}); resp.StatusCode != 422 {
		t.Fatalf("qa without model: %d %v", resp.StatusCode, body)
	}
}

func jsonNumber(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
