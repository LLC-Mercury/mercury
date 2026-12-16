package httpapi

import (
	"archive/zip"
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"mercury/internal/blob"
)

const apiSkill = "---\nname: refund-policy\ndescription: How to handle refunds\n---\n\nAsk for the order number first.\n"

func (e *env) upload(t *testing.T, path, token, name string, data []byte) (*http.Response, map[string]any) {
	t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	fw, _ := mw.CreateFormFile("file", name)
	fw.Write(data)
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
	return resp, out
}

func TestAgentsAPI(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Studio.SetBlobs(blob.NewFS(t.TempDir())) })
	ann, orbit := e.signUp(t, "ann@example.com")
	viewer := e.member(t, ann, orbit, "vi@example.com", "viewer")

	// Strategies: a read-only list.
	resp, b := e.do(t, "GET", "/api/v1/agent-strategies", ann, nil)
	list, _ := b["data"].([]any)
	if resp.StatusCode != 200 || len(list) < 2 || list[0].(map[string]any)["id"] != "function_calling" || list[1].(map[string]any)["id"] != "react" {
		t.Fatalf("strategies: %d %v", resp.StatusCode, b)
	}

	// An agent and an assistant live side by side.
	e.do(t, "POST", orbit+"/assistants", ann, map[string]string{"name": "Plain"})
	resp, b = e.do(t, "POST", orbit+"/agents", ann, map[string]string{"name": "Scout", "role": "Researcher", "description": "Finds facts", "icon": "🔎"})
	if resp.StatusCode != 201 {
		t.Fatalf("create agent: %d %v", resp.StatusCode, b)
	}
	id := b["id"].(string)
	if b["config"].(map[string]any)["kind"] != "agent" || b["created_by"] == "" {
		t.Fatalf("agent: %v", b)
	}
	_, b = e.do(t, "GET", orbit+"/agents", ann, nil)
	if got := b["data"].([]any); len(got) != 1 || got[0].(map[string]any)["id"] != id {
		t.Fatalf("agents: %v", b)
	}
	_, b = e.do(t, "GET", orbit+"/assistants", ann, nil)
	if len(b["data"].([]any)) != 2 {
		t.Fatalf("all assistants: %v", b)
	}
	for kind, want := range map[string]int{"agent": 1, "assistant": 1} {
		_, b = e.do(t, "GET", orbit+"/assistants?kind="+kind, ann, nil)
		if len(b["data"].([]any)) != want {
			t.Fatalf("kind=%s: %v", kind, b)
		}
	}

	// Strategy and skills are saved through the ordinary update.
	resp, b = e.do(t, "PUT", orbit+"/assistants/"+id, ann, map[string]any{"name": "Scout", "config": map[string]any{"agent": map[string]any{"strategy": "nope"}}})
	if resp.StatusCode != 422 {
		t.Fatalf("bad strategy: %d %v", resp.StatusCode, b)
	}

	// Skills: create, upload .md and .zip, export, rights.
	if resp, _ = e.do(t, "POST", orbit+"/skills", viewer, map[string]any{"name": "x", "description": "d", "body": "b"}); resp.StatusCode != 403 {
		t.Fatalf("viewer created a skill: %d", resp.StatusCode)
	}
	resp, b = e.upload(t, orbit+"/skills/upload", ann, "SKILL.md", []byte(apiSkill))
	if resp.StatusCode != 201 || b["skill"].(map[string]any)["name"] != "refund-policy" {
		t.Fatalf("upload md: %d %v", resp.StatusCode, b)
	}
	skillID := b["skill"].(map[string]any)["id"].(string)
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	w, _ := zw.Create("pack/SKILL.md")
	w.Write([]byte(strings.Replace(apiSkill, "refund-policy", "from-zip", 1)))
	w, _ = zw.Create("pack/../../evil.md")
	w.Write([]byte("x"))
	zw.Close()
	if resp, b = e.upload(t, orbit+"/skills/upload", ann, "pack.zip", zb.Bytes()); resp.StatusCode != 422 {
		t.Fatalf("path traversal in zip: %d %v", resp.StatusCode, b)
	}
	if resp, _ = e.upload(t, orbit+"/skills/upload", ann, "a.exe", []byte("MZ")); resp.StatusCode != 422 {
		t.Fatalf("bad upload type: %d", resp.StatusCode)
	}
	if resp, _ = e.upload(t, orbit+"/skills/upload", ann, "SKILL.md", []byte(apiSkill)); resp.StatusCode != 422 {
		t.Fatalf("duplicate: %d", resp.StatusCode)
	}
	_, b = e.do(t, "GET", orbit+"/skills", viewer, nil)
	if len(b["data"].([]any)) != 1 {
		t.Fatalf("viewer list: %v", b)
	}
	req, _ := http.NewRequest("GET", e.srv.URL+orbit+"/skills/"+skillID+"/export", nil)
	req.Header.Set("Authorization", "Bearer "+ann)
	r2, _ := e.client.Do(req)
	exported, _ := io.ReadAll(r2.Body)
	r2.Body.Close()
	if !strings.Contains(string(exported), "name: refund-policy") || !strings.Contains(string(exported), "Ask for the order number") {
		t.Fatalf("export: %s", exported)
	}
	if resp, _ = e.do(t, "DELETE", orbit+"/skills/"+skillID, ann, nil); resp.StatusCode != 204 {
		t.Fatalf("delete skill: %d", resp.StatusCode)
	}

	// Files.
	resp, b = e.upload(t, orbit+"/assistants/"+id+"/files", ann, "notes.md", []byte("# Price list\nCoffee costs 3."))
	if resp.StatusCode != 201 || b["name"] != "notes.md" {
		t.Fatalf("upload file: %d %v", resp.StatusCode, b)
	}
	if resp, _ = e.upload(t, orbit+"/assistants/"+id+"/files", ann, "tool.exe", []byte("MZ")); resp.StatusCode != 422 {
		t.Fatalf("exe file: %d", resp.StatusCode)
	}
	_, b = e.do(t, "GET", orbit+"/assistants/"+id+"/files", ann, nil)
	files := b["data"].([]any)
	if len(files) != 1 {
		t.Fatalf("files: %v", b)
	}
	fid := files[0].(map[string]any)["id"].(string)
	if resp, _ = e.do(t, "DELETE", orbit+"/assistants/"+id+"/files/"+fid, ann, nil); resp.StatusCode != 204 {
		t.Fatalf("delete file: %d", resp.StatusCode)
	}

	// Build needs a model.
	if resp, _ = e.do(t, "POST", orbit+"/assistants/"+id+"/build", ann, map[string]any{"messages": []any{map[string]string{"role": "user", "content": "hi"}}}); resp.StatusCode != 409 {
		t.Fatalf("build without a model: %d", resp.StatusCode)
	}
}
