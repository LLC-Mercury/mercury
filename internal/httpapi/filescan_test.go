package httpapi

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"mercury/internal/connector"
	"mercury/internal/egress"
	"mercury/internal/filescan"
	"mercury/internal/jobs"
	"mercury/internal/library"
	"mercury/internal/secrets"
)

// tinyClamd answers VERSION and INSTREAM; a stream that holds "EICAR" is a virus.
func tinyClamd(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				cmd, one := []byte{}, make([]byte, 1)
				for {
					if _, err := c.Read(one); err != nil {
						return
					}
					if one[0] == 0 {
						break
					}
					cmd = append(cmd, one[0])
				}
				if string(cmd) == "zVERSION" {
					c.Write([]byte("ClamAV 1.4.0\x00"))
					return
				}
				var all []byte
				hdr := make([]byte, 4)
				for {
					if _, err := io.ReadFull(c, hdr); err != nil {
						return
					}
					n := binary.BigEndian.Uint32(hdr)
					if n == 0 {
						break
					}
					buf := make([]byte, n)
					if _, err := io.ReadFull(c, buf); err != nil {
						return
					}
					all = append(all, buf...)
				}
				if bytes.Contains(all, []byte("EICAR")) {
					c.Write([]byte("stream: Eicar-Test-Signature FOUND\x00"))
				} else {
					c.Write([]byte("stream: OK\x00"))
				}
			}()
		}
	}()
	return ln.Addr().String()
}

func multipartBody(name string, data []byte) (*bytes.Buffer, string) {
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	fw, _ := mw.CreateFormFile("file", name)
	fw.Write(data)
	mw.Close()
	return &b, mw.FormDataContentType()
}

func (e *env) scanUpload(t *testing.T, path, token, name string, data []byte) (*http.Response, map[string]any) {
	t.Helper()
	b, ct := multipartBody(name, data)
	req, _ := http.NewRequest("POST", e.srv.URL+path, b)
	req.Header.Set("Content-Type", ct)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = decodeBody(resp.Body, &out)
	return resp, out
}

func wantRejected(t *testing.T, what string, resp *http.Response, body map[string]any, rule string) {
	t.Helper()
	er, _ := body["error"].(map[string]any)
	if resp.StatusCode != 422 || er["code"] != "file_rejected" || er["reason"] != rule || er["message"] == "" {
		t.Fatalf("%s: want 422 file_rejected/%s, got %d %v", what, rule, resp.StatusCode, body)
	}
}

func zipOf(t *testing.T, files map[string]string) []byte {
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for n, c := range files {
		w, _ := zw.Create(n)
		w.Write([]byte(c))
	}
	zw.Close()
	return b.Bytes()
}

// One test per upload path (library documents, Q&A import, plugins), plus
// the settings page's API.
func TestFileScanOverHTTP(t *testing.T) {
	dir := t.TempDir()
	clamd := tinyClamd(t)
	key := make([]byte, 32)
	rand.Read(key)
	kr, _ := secrets.NewKeyring(key)
	e := newEnv(t, func(d *Deps) {
		d.MaxUpload = 1 << 20
		q := jobs.NewQueue(d.DB, slog.New(slog.DiscardHandler))
		d.Library = library.New(d.DB, d.Identity, d.Studio, q, library.Options{FilesDir: filepath.Join(dir, "files"), MaxUpload: 1 << 20, Log: slog.New(slog.DiscardHandler)})
		d.FileScan = filescan.New(d.DB, d.Identity, filescan.Options{ClamAddr: clamd, ClamTimeout: 2 * time.Second, Log: slog.New(slog.DiscardHandler)})
		d.Library.SetFileGuard(FileGuard(d.FileScan, d.MaxUpload)) // as cmd/mercury does
		d.Connectors = connector.New(d.DB, kr, d.Identity, egress.NewClient(egress.Options{}),
			connector.Options{Log: slog.New(slog.DiscardHandler), Plugins: connector.PluginOptions{Dir: filepath.Join(dir, "plugins")}})
		t.Cleanup(d.Connectors.Close)
	})
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	owner := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", owner, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	viewer := e.member(t, owner, orbit, "vi@example.com", "viewer")
	_, lib := e.do(t, "POST", orbit+"/libraries", owner, map[string]any{"name": "Docs"})
	docs := orbit + "/libraries/" + lib["id"].(string) + "/documents"
	qa := orbit + "/libraries/" + lib["id"].(string) + "/qa-import"

	// Library documents.
	if resp, body := e.scanUpload(t, docs, owner, "notes.txt", []byte("hello world")); resp.StatusCode != 201 {
		t.Fatalf("clean upload: %d %v", resp.StatusCode, body)
	}
	pe := make([]byte, 256)
	copy(pe, "MZ")
	resp, body := e.scanUpload(t, docs, owner, "invoice.pdf", pe)
	wantRejected(t, "exe as pdf", resp, body, filescan.RuleExecutable)
	resp, body = e.scanUpload(t, docs, owner, "report.pdf", []byte("plain text"))
	wantRejected(t, "text as pdf", resp, body, filescan.RuleTypeMismatch)
	resp, body = e.scanUpload(t, docs, owner, "virus.txt", []byte("hi EICAR hi"))
	wantRejected(t, "virus", resp, body, filescan.RuleMalware)
	macro := zipOf(t, map[string]string{"[Content_Types].xml": "<T/>", "word/document.xml": "<d/>", "word/vbaProject.bin": "VBA"})
	if resp, body := e.scanUpload(t, docs, owner, "m.docx", macro); resp.StatusCode != 201 {
		t.Fatalf("macros are allowed until an orbit forbids them: %d %v", resp.StatusCode, body)
	}
	nothing := func(r *http.Response, b map[string]any) {}
	_ = nothing

	// Q&A import (a CSV).
	if resp, body := e.scanUpload(t, qa, owner, "faq.csv", []byte("q,a\nhow,so\n")); resp.StatusCode != 201 {
		t.Fatalf("clean csv: %d %v", resp.StatusCode, body)
	}
	resp, body = e.scanUpload(t, qa, owner, "faq.csv", pe)
	wantRejected(t, "exe as csv", resp, body, filescan.RuleExecutable)

	// Plugin modules.
	plugins := orbit + "/connectors/plugin-upload"
	resp, body = e.scanUpload(t, plugins, owner, "p.wasm", []byte("not wasm at all"))
	wantRejected(t, "text as plugin", resp, body, filescan.RuleTypeMismatch)
	resp, body = e.scanUpload(t, plugins, owner, "p.wasm", pe)
	wantRejected(t, "exe as plugin", resp, body, filescan.RuleExecutable)
	resp, body = e.scanUpload(t, plugins, owner, "p.wasm", append([]byte("\x00asm\x01\x00\x00\x00"), []byte("EICAR")...))
	wantRejected(t, "virus in a plugin", resp, body, filescan.RuleMalware)
	resp, body = e.scanUpload(t, plugins, owner, "p.wasm", append([]byte("\x00asm\x01\x00\x00\x00"), make([]byte, 16)...))
	if er, _ := body["error"].(map[string]any); er["code"] == "file_rejected" {
		t.Fatalf("a wasm header passes the scan (the connector may still refuse the module): %d %v", resp.StatusCode, body)
	}

	// The settings page: admins only.
	_, st := e.do(t, "GET", orbit+"/file-scan", owner, nil)
	set := st["settings"].(map[string]any)
	cl := st["clamav"].(map[string]any)
	if set["block_macros"] != false || set["clamav"] != true || set["fail_mode"] != "open" || cl["state"] != "connected" {
		t.Fatalf("defaults: %v", st)
	}
	blocked := st["blocked"].([]any)
	if len(blocked) != 7 || blocked[0].(map[string]any)["source"] != "plugin" || blocked[0].(map[string]any)["actor_name"] != "Ann" {
		t.Fatalf("blocked list (%d): %v", len(blocked), blocked)
	}
	if resp, _ := e.do(t, "GET", orbit+"/file-scan", viewer, nil); resp.StatusCode != 403 {
		t.Fatalf("viewer reads: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "PUT", orbit+"/file-scan", viewer, map[string]any{"block_macros": true, "clamav": true, "fail_mode": "open"}); resp.StatusCode != 403 {
		t.Fatalf("viewer writes: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "PUT", orbit+"/file-scan", owner, map[string]any{"block_macros": true, "clamav": true, "fail_mode": "sometimes"}); resp.StatusCode != 422 {
		t.Fatalf("bad fail mode: %d", resp.StatusCode)
	}
	if resp, body := e.do(t, "PUT", orbit+"/file-scan", owner, map[string]any{"block_macros": true, "clamav": true, "fail_mode": "closed"}); resp.StatusCode != 200 {
		t.Fatalf("save: %d %v", resp.StatusCode, body)
	}
	resp, body = e.scanUpload(t, docs, owner, "m2.docx", macro)
	wantRejected(t, "macros once forbidden", resp, body, filescan.RuleMacros)
	_, au := e.do(t, "GET", orbit+"/audit?action=file_scan.*", owner, nil)
	if len(au["data"].([]any)) != 1 {
		t.Fatalf("audit: %v", au)
	}
	_, bl := e.do(t, "GET", orbit+"/file-scan/blocked?limit=2", owner, nil)
	if len(bl["data"].([]any)) != 2 {
		t.Fatalf("blocked limit: %v", bl)
	}
}

// The fail mode on the page: with the antivirus down, "closed" refuses and "open" lets files in.
func TestFileScanFailModeOverHTTP(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := ln.Addr().String()
	ln.Close()
	e := newEnv(t, func(d *Deps) {
		q := jobs.NewQueue(d.DB, slog.New(slog.DiscardHandler))
		d.Library = library.New(d.DB, d.Identity, d.Studio, q, library.Options{FilesDir: filepath.Join(t.TempDir(), "files"), MaxUpload: 1 << 20, Log: slog.New(slog.DiscardHandler)})
		d.FileScan = filescan.New(d.DB, d.Identity, filescan.Options{ClamAddr: dead, ClamTimeout: time.Second, Log: slog.New(slog.DiscardHandler)})
		d.Library.SetFileGuard(FileGuard(d.FileScan, 1<<20))
	})
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	owner := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", owner, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	_, lib := e.do(t, "POST", orbit+"/libraries", owner, map[string]any{"name": "Docs"})
	docs := orbit + "/libraries/" + lib["id"].(string) + "/documents"

	_, st := e.do(t, "GET", orbit+"/file-scan", owner, nil)
	if st["clamav"].(map[string]any)["state"] != "error" {
		t.Fatalf("status: %v", st["clamav"])
	}
	if resp, body := e.scanUpload(t, docs, owner, "a.txt", []byte("hello")); resp.StatusCode != 201 {
		t.Fatalf("fail open: %d %v", resp.StatusCode, body)
	}
	e.do(t, "PUT", orbit+"/file-scan", owner, map[string]any{"block_macros": false, "clamav": true, "fail_mode": "closed"})
	resp, body := e.scanUpload(t, docs, owner, "b.txt", []byte("hello again"))
	wantRejected(t, "fail closed", resp, body, filescan.RuleAVUnavailable)
}
