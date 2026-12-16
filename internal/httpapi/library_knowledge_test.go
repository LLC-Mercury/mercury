package httpapi

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mercury/internal/egress"
	"mercury/internal/filescan"
	"mercury/internal/jobs"
	"mercury/internal/library"
	"mercury/internal/secrets"
)

const pipelineSample = "Доставка заказов. Курьер привозит заказ за два дня по Москве.\n\nПишите на help@shop.ru или смотрите https://shop.ru/help подробнее.\n\n" +
	"Возврат товара возможен в течение четырнадцати дней, если сохранён чек и упаковка товара."

// previewMultipart sends a sample file with the pipeline steps as JSON.
func (e *env) previewMultipart(t *testing.T, path, token, name, text string, steps any) (*http.Response, map[string]any) {
	t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	if steps != nil {
		raw, _ := json.Marshal(steps)
		mw.WriteField("steps", string(raw))
	}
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
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func TestKnowledgePipelineOverHTTP(t *testing.T) {
	e, _ := newSourcesEnv(t)
	ann, orbit := e.signUp(t, "ann@example.com")
	viewer := e.member(t, ann, orbit, "vi@example.com", "viewer")
	editor := e.member(t, ann, orbit, "ed@example.com", "editor")
	_, l := e.do(t, "POST", orbit+"/libraries", editor, map[string]string{"name": "Help"})
	lib := orbit + "/libraries/" + l["id"].(string)
	pipe := lib + "/pipeline"

	// the default pipeline
	resp, p := e.do(t, "GET", pipe, viewer, nil)
	steps, _ := p["steps"].([]any)
	if resp.StatusCode != 200 || p["default"] != true || p["version"].(float64) != 0 || len(steps) != 6 {
		t.Fatalf("get: %d %v", resp.StatusCode, p)
	}
	if resp, _ := e.do(t, "GET", pipe, "", nil); resp.StatusCode != 401 {
		t.Fatalf("anonymous: %d", resp.StatusCode)
	}

	// edit: clean rules and metadata
	steps[1].(map[string]any)["clean"].(map[string]any)["strip_emails"] = true
	steps[1].(map[string]any)["clean"].(map[string]any)["rules"] = []any{map[string]any{"pattern": `Доставка`, "replace": "Отправка"}}
	steps[4] = map[string]any{"type": "metadata", "enabled": true, "metadata": []any{map[string]any{"key": "team", "value": "support"}}}
	body := map[string]any{"steps": steps}
	if resp, _ := e.do(t, "PUT", pipe, viewer, body); resp.StatusCode != 403 {
		t.Fatalf("viewer save: %d", resp.StatusCode)
	}
	bad := map[string]any{"steps": []any{map[string]any{"type": "embed", "enabled": true}}}
	if resp, b := e.do(t, "PUT", pipe, editor, bad); resp.StatusCode != 422 || errBody(b)["code"] != "validation" {
		t.Fatalf("bad pipeline: %d %v", resp.StatusCode, b)
	}
	resp, p = e.do(t, "PUT", pipe, editor, body)
	if resp.StatusCode != 200 || p["version"].(float64) != 1 || p["default"] == true {
		t.Fatalf("save: %d %v", resp.StatusCode, p)
	}

	// preview a sample file: nothing is stored
	resp, pv := e.previewMultipart(t, pipe+"/preview", viewer, "sample.txt", pipelineSample, p["steps"])
	chunks, _ := pv["chunks"].([]any)
	if resp.StatusCode != 200 || len(chunks) == 0 {
		t.Fatalf("preview: %d %v", resp.StatusCode, pv)
	}
	first := chunks[0].(map[string]any)
	if !strings.Contains(first["content"].(string), "Отправка") || strings.Contains(first["content"].(string), "help@shop.ru") ||
		first["metadata"].(map[string]any)["team"] != "support" {
		t.Fatalf("preview chunk: %v", first)
	}
	// without steps the saved pipeline runs
	if resp, pv = e.previewMultipart(t, pipe+"/preview", viewer, "sample.txt", pipelineSample, nil); resp.StatusCode != 200 || pv["total"].(float64) == 0 {
		t.Fatalf("saved pipeline preview: %d %v", resp.StatusCode, pv)
	}
	if resp, pv = e.previewMultipart(t, pipe+"/preview", viewer, "sample.exe", "MZ", nil); resp.StatusCode != 422 {
		t.Fatalf("unsupported sample: %d %v", resp.StatusCode, pv)
	}
	_, docs := e.do(t, "GET", lib+"/documents", viewer, nil)
	if len(docs["data"].([]any)) != 0 {
		t.Fatalf("a preview stored a document: %v", docs)
	}

	// an existing document, reprocess
	doc := e.uploadFile(t, lib+"/documents", editor, "faq.md", pipelineSample)
	waitDocs(t, e, lib, viewer)
	if resp, pv = e.do(t, "POST", pipe+"/preview", viewer, map[string]any{"document_id": doc["id"]}); resp.StatusCode != 200 || pv["total"].(float64) == 0 {
		t.Fatalf("document preview: %d %v", resp.StatusCode, pv)
	}
	if resp, _ = e.do(t, "POST", pipe+"/preview", viewer, map[string]any{}); resp.StatusCode != 422 {
		t.Fatalf("preview of nothing: %d", resp.StatusCode)
	}
	if resp, _ = e.do(t, "POST", pipe+"/reprocess", viewer, nil); resp.StatusCode != 403 {
		t.Fatalf("viewer reprocess: %d", resp.StatusCode)
	}
	if resp, b := e.do(t, "POST", pipe+"/reprocess", editor, nil); resp.StatusCode != 202 || b["queued"].(float64) != 1 {
		t.Fatalf("reprocess: %d %v", resp.StatusCode, b)
	}
	waitDocs(t, e, lib, viewer)
	_, got := e.do(t, "GET", lib+"/documents/"+doc["id"].(string), viewer, nil)
	if got["pipeline_version"].(float64) != 1 || got["status"] != "ready" {
		t.Fatalf("document after reprocess: %v", got)
	}
	_, sr := e.do(t, "POST", lib+"/search", viewer, map[string]any{"query": "Отправка заказов курьер"})
	hits, _ := sr["hits"].([]any)
	if len(hits) == 0 || hits[0].(map[string]any)["metadata"].(map[string]any)["team"] != "support" {
		t.Fatalf("search lacks the passage metadata: %v", sr)
	}
	// the audit log has the pipeline changes
	_, au := e.do(t, "GET", orbit+"/audit", ann, nil)
	raw, _ := json.Marshal(au)
	if !strings.Contains(string(raw), "library.pipeline.save") || !strings.Contains(string(raw), "library.pipeline.reprocess") {
		t.Fatalf("audit: %s", raw)
	}
}

func waitDocs(t *testing.T, e *env, lib, token string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		_, b := e.do(t, "GET", lib+"/documents", token, nil)
		busy := false
		for _, d := range b["data"].([]any) {
			switch d.(map[string]any)["status"] {
			case "ready", "error":
			default:
				busy = true
			}
		}
		if !busy {
			return
		}
	}
	t.Fatal("indexing did not finish")
}

// The sample of a pipeline preview is an upload like any other: it is scanned.
func TestPipelinePreviewIsScanned(t *testing.T) {
	dir := t.TempDir()
	clamd := tinyClamd(t)
	e := newEnv(t, func(d *Deps) {
		d.MaxUpload = 1 << 20
		q := jobs.NewQueue(d.DB, slog.New(slog.DiscardHandler))
		d.Library = library.New(d.DB, d.Identity, d.Studio, q, library.Options{FilesDir: filepath.Join(dir, "files"), MaxUpload: 1 << 20, Log: slog.New(slog.DiscardHandler)})
		d.FileScan = filescan.New(d.DB, d.Identity, filescan.Options{ClamAddr: clamd, ClamTimeout: 2 * time.Second, Log: slog.New(slog.DiscardHandler)})
		d.Library.SetFileGuard(FileGuard(d.FileScan, d.MaxUpload))
	})
	ann, orbit := e.signUp(t, "ann@example.com")
	_, l := e.do(t, "POST", orbit+"/libraries", ann, map[string]string{"name": "Help"})
	path := orbit + "/libraries/" + l["id"].(string) + "/pipeline/preview"
	resp, body := e.previewMultipart(t, path, ann, "virus.txt", "X5O!P%@AP EICAR-STANDARD-ANTIVIRUS-TEST-FILE", nil)
	wantRejected(t, "preview of a virus", resp, body, "malware")
	if resp, body = e.previewMultipart(t, path, ann, "ok.txt", pipelineSample, nil); resp.StatusCode != 200 {
		t.Fatalf("clean sample: %d %v", resp.StatusCode, body)
	}
}

func TestExternalKnowledgeOverHTTP(t *testing.T) {
	e, _ := newSourcesEnv(t)
	ann, orbit := e.signUp(t, "ann@example.com")
	viewer := e.member(t, ann, orbit, "vi@example.com", "viewer")
	editor := e.member(t, ann, orbit, "ed@example.com", "editor")

	var lastAuth string
	var lastBody map[string]any
	status := 200
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		lastBody = nil
		json.Unmarshal(raw, &lastBody)
		w.WriteHeader(status)
		io.WriteString(w, `{"records":[{"content":"Delivery takes two days.","score":0.9,"title":"Delivery","metadata":{"a":1}}]}`)
	}))
	t.Cleanup(remote.Close)

	apis := orbit + "/external-knowledge-apis"
	api := map[string]any{"name": "Wiki", "endpoint": remote.URL + "/retrieve", "api_key": "very-secret"}
	for _, tok := range []string{viewer, editor} {
		if resp, _ := e.do(t, "POST", apis, tok, api); resp.StatusCode != 403 {
			t.Fatalf("non-admin create: %d", resp.StatusCode)
		}
		if resp, _ := e.do(t, "POST", apis+"/check", tok, map[string]any{"endpoint": api["endpoint"]}); resp.StatusCode != 403 {
			t.Fatalf("non-admin check: %d", resp.StatusCode)
		}
	}
	if resp, _ := e.do(t, "POST", apis, "", api); resp.StatusCode != 401 {
		t.Fatalf("anonymous create: %d", resp.StatusCode)
	}
	if resp, b := e.do(t, "POST", apis, ann, map[string]any{"name": "W", "endpoint": "ftp://x"}); resp.StatusCode != 422 {
		t.Fatalf("bad endpoint: %d %v", resp.StatusCode, b)
	}
	resp, created := e.do(t, "POST", apis, ann, api)
	raw, _ := json.Marshal(created)
	if resp.StatusCode != 201 || created["has_key"] != true || strings.Contains(string(raw), "very-secret") {
		t.Fatalf("create: %d %s", resp.StatusCode, raw)
	}
	id := created["id"].(string)

	// anyone in the orbit lists them (an editor picks one); the key never comes back
	for _, tok := range []string{viewer, editor, ann} {
		resp, list := e.do(t, "GET", apis, tok, nil)
		raw, _ = json.Marshal(list)
		if resp.StatusCode != 200 || len(list["data"].([]any)) != 1 || strings.Contains(string(raw), "very-secret") {
			t.Fatalf("list: %d %s", resp.StatusCode, raw)
		}
	}

	// check the connection: of the saved API, then of a form
	resp, chk := e.do(t, "POST", apis+"/check", ann, map[string]any{"id": id, "knowledge_id": "kb-1"})
	if resp.StatusCode != 200 || chk["ok"] != true || lastAuth != "Bearer very-secret" || lastBody["knowledge_id"] != "kb-1" {
		t.Fatalf("check: %d %v auth %q body %v", resp.StatusCode, chk, lastAuth, lastBody)
	}
	status = 401
	if _, chk = e.do(t, "POST", apis+"/check", ann, map[string]any{"id": id}); chk["ok"] != false || chk["code"] != "external_unauthorized" {
		t.Fatalf("failed check: %v", chk)
	}
	status = 200

	// an external library: created by an editor, searched through the sandbox
	lib := map[string]any{"name": "Remote wiki", "kind": "external", "external": map[string]any{"api_id": id, "knowledge_id": "kb-7", "top_k": 4, "score_threshold": 0.2}}
	if resp, b := e.do(t, "POST", orbit+"/libraries", editor, map[string]any{"name": "X", "kind": "external", "external": map[string]any{"api_id": "nope", "knowledge_id": "k"}}); resp.StatusCode != 422 {
		t.Fatalf("unknown api: %d %v", resp.StatusCode, b)
	}
	resp, l := e.do(t, "POST", orbit+"/libraries", editor, lib)
	if resp.StatusCode != 201 || l["kind"] != "external" || l["external"].(map[string]any)["knowledge_id"] != "kb-7" {
		t.Fatalf("create library: %d %v", resp.StatusCode, l)
	}
	path := orbit + "/libraries/" + l["id"].(string)
	resp, sr := e.do(t, "POST", path+"/search", viewer, map[string]any{"query": "how long is delivery"})
	hits, _ := sr["hits"].([]any)
	if resp.StatusCode != 200 || len(hits) != 1 || hits[0].(map[string]any)["external"] != true || lastBody["top_k"].(float64) != 4 || lastBody["query"] != "how long is delivery" {
		t.Fatalf("search: %d %v body %v", resp.StatusCode, sr, lastBody)
	}
	if resp, b := e.scanUpload(t, path+"/documents", editor, "a.txt", []byte("hello")); resp.StatusCode != 422 {
		t.Fatalf("upload to an external library: %d %v", resp.StatusCode, b)
	}
	// errors surface with a clear code
	status = 500
	resp, sr = e.do(t, "POST", path+"/search", viewer, map[string]any{"query": "q"})
	if resp.StatusCode != 502 || errBody(sr)["code"] != "external_error" {
		t.Fatalf("failing API: %d %v", resp.StatusCode, sr)
	}
	status = 200

	// an API in use cannot be deleted; one that is free can
	if resp, b := e.do(t, "DELETE", apis+"/"+id, ann, nil); resp.StatusCode != 422 || errBody(b)["reason"] != "in_use" {
		t.Fatalf("delete in use: %d %v", resp.StatusCode, b)
	}
	if resp, _ := e.do(t, "PATCH", apis+"/"+id, editor, map[string]any{"name": "x"}); resp.StatusCode != 403 {
		t.Fatalf("editor patch: %d", resp.StatusCode)
	}
	if resp, up := e.do(t, "PATCH", apis+"/"+id, ann, map[string]any{"name": "Renamed"}); resp.StatusCode != 200 || up["name"] != "Renamed" || up["has_key"] != true {
		t.Fatalf("patch: %d %v", resp.StatusCode, up)
	}
	e.do(t, "DELETE", path, editor, nil)
	if resp, _ := e.do(t, "DELETE", apis+"/"+id, editor, nil); resp.StatusCode != 403 {
		t.Fatalf("editor delete: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "DELETE", apis+"/"+id, ann, nil); resp.StatusCode != 204 {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	_, au := e.do(t, "GET", orbit+"/audit", ann, nil)
	raw, _ = json.Marshal(au)
	for _, a := range []string{"external_knowledge_api.create", "external_knowledge_api.update", "external_knowledge_api.delete"} {
		if !strings.Contains(string(raw), a) {
			t.Errorf("audit lacks %s", a)
		}
	}
}

// A private address is blocked by egress unless the operator allowed it.
func TestExternalKnowledgeEgressOverHTTP(t *testing.T) {
	key := make([]byte, 32)
	rand.Read(key)
	kr, _ := secrets.NewKeyring(key)
	e := newEnv(t, func(d *Deps) {
		q := jobs.NewQueue(d.DB, slog.New(slog.DiscardHandler))
		d.Library = library.New(d.DB, d.Identity, d.Studio, q, library.Options{FilesDir: filepath.Join(t.TempDir(), "files"), Log: slog.New(slog.DiscardHandler)})
		// the default egress policy: private addresses are blocked
		d.Library.EnableSources(library.SourceOptions{Keys: kr, Client: egress.NewClient(egress.Options{})})
	})
	ann, orbit := e.signUp(t, "ann@example.com")
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("a blocked address was contacted")
		io.WriteString(w, `{"records":[]}`)
	}))
	t.Cleanup(remote.Close)
	resp, chk := e.do(t, "POST", orbit+"/external-knowledge-apis/check", ann, map[string]any{"endpoint": remote.URL})
	if resp.StatusCode != 200 || chk["ok"] != false || chk["code"] != "egress_blocked" {
		t.Fatalf("check: %d %v", resp.StatusCode, chk)
	}
}

func TestDataSourcesOverHTTP(t *testing.T) {
	e, site := newSourcesEnv(t)
	ann, orbit := e.signUp(t, "ann@example.com")
	viewer := e.member(t, ann, orbit, "vi@example.com", "viewer")
	editor := e.member(t, ann, orbit, "ed@example.com", "editor")
	_, l1 := e.do(t, "POST", orbit+"/libraries", editor, map[string]string{"name": "Help"})
	_, l2 := e.do(t, "POST", orbit+"/libraries", editor, map[string]string{"name": "Wiki"})
	lib1, lib2 := l1["id"].(string), l2["id"].(string)
	ds := orbit + "/data-sources"

	web := func(lib string) map[string]any {
		return map[string]any{"library_id": lib, "kind": "web", "config": map[string]any{"url": site + "/", "max_depth": 1}}
	}
	for _, tok := range []string{viewer, editor} {
		if resp, _ := e.do(t, "POST", ds, tok, web(lib1)); resp.StatusCode != 403 {
			t.Fatalf("non-admin connect: %d", resp.StatusCode)
		}
	}
	if resp, _ := e.do(t, "GET", ds, "", nil); resp.StatusCode != 401 {
		t.Fatalf("anonymous list: %d", resp.StatusCode)
	}
	for _, lib := range []string{lib1, lib2} {
		resp, b := e.do(t, "POST", ds, ann, web(lib))
		if resp.StatusCode != 201 || b["kind"] != "web" {
			t.Fatalf("connect: %d %v", resp.StatusCode, b)
		}
		e.waitIdle(t, orbit+"/libraries/"+lib+"/sources", ann, b["id"].(string))
	}
	tokenBody := map[string]any{"library_id": lib1, "kind": "notion", "token": sourcesTestToken}
	resp, nb := e.do(t, "POST", ds, ann, tokenBody)
	raw, _ := json.Marshal(nb)
	if resp.StatusCode != 201 || strings.Contains(string(raw), sourcesTestToken) {
		t.Fatalf("connect notion: %d %s", resp.StatusCode, raw)
	}
	e.waitIdle(t, orbit+"/libraries/"+lib1+"/sources", ann, nb["id"].(string))

	resp, list := e.do(t, "GET", ds, viewer, nil)
	raw, _ = json.Marshal(list)
	data, _ := list["data"].([]any)
	if resp.StatusCode != 200 || len(data) != 2 || strings.Contains(string(raw), sourcesTestToken) || strings.Contains(string(raw), "sealed") {
		t.Fatalf("list: %d %s", resp.StatusCode, raw)
	}
	var webConn, notionConn map[string]any
	for _, d := range data {
		c := d.(map[string]any)
		if c["kind"] == "web" {
			webConn = c
		} else {
			notionConn = c
		}
	}
	if len(webConn["libraries"].([]any)) != 2 || notionConn["account"] != "Acme" || notionConn["has_token"] != true || webConn["documents"].(float64) == 0 {
		t.Fatalf("connections: %v", data)
	}

	// reconnect
	rc := ds + "/" + notionConn["id"].(string) + "/reconnect"
	if resp, _ := e.do(t, "POST", rc, editor, map[string]any{"token": sourcesTestToken}); resp.StatusCode != 403 {
		t.Fatalf("editor reconnect: %d", resp.StatusCode)
	}
	if resp, b := e.do(t, "POST", rc, ann, map[string]any{"token": "ntn_" + strings.Repeat("z", 30)}); resp.StatusCode != 422 || errBody(b)["code"] != "notion_unauthorized" {
		t.Fatalf("wrong token: %d %v", resp.StatusCode, b)
	}
	if resp, b := e.do(t, "POST", rc, ann, map[string]any{"token": sourcesTestToken}); resp.StatusCode != 200 || b["kind"] != "notion" {
		t.Fatalf("reconnect: %d %v", resp.StatusCode, b)
	}
	if resp, _ := e.do(t, "POST", ds+"/"+webConn["id"].(string)+"/reconnect", ann, map[string]any{"token": "x"}); resp.StatusCode != 422 {
		t.Fatalf("reconnect of a website: %d", resp.StatusCode)
	}
	e.waitIdle(t, orbit+"/libraries/"+lib1+"/sources", ann, notionConn["libraries"].([]any)[0].(map[string]any)["source_id"].(string))

	// disconnect: refused while in use, with the knowledge bases named; then forced
	one := ds + "/" + webConn["id"].(string)
	if resp, _ := e.do(t, "DELETE", one, editor, nil); resp.StatusCode != 403 {
		t.Fatalf("editor disconnect: %d", resp.StatusCode)
	}
	resp, b := e.do(t, "DELETE", one, ann, nil)
	extra, _ := errBody(b)["extra"].(map[string]any)
	if resp.StatusCode != 409 || errBody(b)["code"] != "in_use" || len(extra["libraries"].([]any)) != 2 {
		t.Fatalf("disconnect in use: %d %v", resp.StatusCode, b)
	}
	resp, b = e.do(t, "DELETE", one+"?force=true", ann, nil)
	if resp.StatusCode != 200 || b["removed_documents"].(float64) == 0 {
		t.Fatalf("forced disconnect: %d %v", resp.StatusCode, b)
	}
	_, list = e.do(t, "GET", ds, ann, nil)
	if len(list["data"].([]any)) != 1 {
		t.Fatalf("after disconnect: %v", list)
	}
	if resp, _ := e.do(t, "DELETE", one, ann, nil); resp.StatusCode != 404 {
		t.Fatalf("disconnect twice: %d", resp.StatusCode)
	}
	_, au := e.do(t, "GET", orbit+"/audit", ann, nil)
	raw, _ = json.Marshal(au)
	for _, a := range []string{"data_source.connect", "data_source.reconnect", "data_source.disconnect"} {
		if !strings.Contains(string(raw), a) {
			t.Errorf("audit lacks %s", a)
		}
	}
}
