package httpapi

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mercury/internal/connector"
	"mercury/internal/egress"
	"mercury/internal/secrets"
	"mercury/internal/store"
	"mercury/internal/testenv"
)

func TestPluginUploadCreateTry(t *testing.T) {
	testenv.SkipWasmUnderRace(t)
	wasm, err := os.ReadFile(filepath.Join("..", "..", "plugins", "examples", "texttools", "texttools.wasm"))
	if err != nil {
		t.Skip("sample plugin is not built")
	}
	dir := t.TempDir()
	var kr *secrets.Keyring
	var db *store.DB
	e := newEnv(t, func(d *Deps) {
		key := make([]byte, 32)
		rand.Read(key)
		kr, _ = secrets.NewKeyring(key)
		db = d.DB
		d.Connectors = connector.New(d.DB, kr, d.Identity, egress.NewClient(egress.Options{}),
			connector.Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Plugins: connector.PluginOptions{Dir: dir}})
		t.Cleanup(d.Connectors.Close)
	})
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	owner := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", owner, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	// The test's connector service has its own keyring: give the orbit a key it can open.
	dek, _ := kr.NewWrappedDEK()
	if _, err := db.W.Exec(`UPDATE secrets_keys SET wrapped_dek = ?`, dek); err != nil {
		t.Fatal(err)
	}
	viewer := e.member(t, owner, orbit, "vi@example.com", "viewer")

	send := func(token, name string, body []byte) (*http.Response, map[string]any) {
		var b bytes.Buffer
		mw := multipart.NewWriter(&b)
		fw, _ := mw.CreateFormFile("file", name)
		fw.Write(body)
		mw.Close()
		req, _ := http.NewRequest("POST", e.srv.URL+orbit+"/connectors/plugin-upload", &b)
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
	if resp, _ := send(viewer, "t.wasm", wasm); resp.StatusCode != 403 {
		t.Fatalf("viewer upload: %d", resp.StatusCode)
	}
	if resp, body := send(owner, "t.wasm", []byte("not wasm")); resp.StatusCode != 422 {
		t.Fatalf("bad file: %d %v", resp.StatusCode, body)
	}
	resp, up := send(owner, "texttools.wasm", wasm)
	if resp.StatusCode != 201 {
		t.Fatalf("upload: %d %v", resp.StatusCode, up)
	}
	sha := up["sha256"].(string)
	manifest := up["manifest"].(map[string]any)
	if len(sha) != 64 || manifest["name"] != "Text tools" {
		t.Fatalf("upload answer: %v", up)
	}

	resp, c := e.do(t, "POST", orbit+"/connectors", owner, map[string]any{"kind": "plugin", "name": "Text tools",
		"config": map[string]any{"plugin_sha": sha}, "spec": mustJSON(manifest), "env": map[string]string{"token": "sk-http-secret-1"}})
	if resp.StatusCode != 201 || c["kind"] != "plugin" || len(c["tools"].([]any)) != 6 {
		t.Fatalf("create: %d %v", resp.StatusCode, c)
	}
	if strings.Contains(mustJSON(c), "sk-http-secret") {
		t.Fatal("secret in the response")
	}
	id := c["id"].(string)
	resp, out := e.do(t, "POST", orbit+"/connectors/"+id+"/tools/slugify/try", owner, map[string]any{"arguments": map[string]any{"text": "Hello, Мир"}})
	if resp.StatusCode != 200 || out["text"] != "hello-mir" {
		t.Fatalf("try: %d %v", resp.StatusCode, out)
	}
	if resp, _ = e.do(t, "POST", orbit+"/connectors/"+id+"/tools/slugify/try", "", nil); resp.StatusCode != 401 {
		t.Fatalf("anonymous try: %d", resp.StatusCode)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
