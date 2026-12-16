package library

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"mercury/internal/identity"
)

const (
	dRoot   = "folderRoot0001"
	dSub    = "folderSub00001"
	dArch   = "folderArch0001"
	dDoc    = "docPolicy00001"
	dSheet  = "sheetPrices001"
	dSlides = "slidesDeck0001"
	dTxt    = "fileNotesTxt01"
	dDocx   = "fileManual0001"
	dDeep   = "fileDeepMd0001"
	dOld    = "fileOldArch001"
	dPNG    = "filePicture001"
	dForm   = "formSurvey0001"
	dHuge   = "fileHuge000001"
)

type fdFile struct {
	id, name, mime, parent, modified, md5 string
	size                                  string
	md, plain, csv                        string // exports
	data                                  []byte // alt=media
	shared                                bool   // listed under "shared with me"
}

type fakeDrive struct {
	t     *testing.T
	srv   *httptest.Server
	priv  *rsa.PrivateKey
	email string

	mu         sync.Mutex
	files      map[string]*fdFile
	hits       map[string]int
	tokens     map[string]bool
	tokenCalls int
	rejectKey  bool
	failList   bool
	limited    int // answer 403 rateLimitExceeded to this many file reads first
	noMarkdown bool
	badJWT     string
}

func (f *fakeDrive) count(kind string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[kind]
}

func zipBytes(t *testing.T, files map[string]string) []byte {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, body := range files {
		fw, _ := w.Create(name)
		fw.Write([]byte(body))
	}
	w.Close()
	return buf.Bytes()
}

func newFakeDrive(t *testing.T) *fakeDrive {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeDrive{t: t, priv: priv, email: "mercury@proj.iam.gserviceaccount.com", files: map[string]*fdFile{}, hits: map[string]int{}, tokens: map[string]bool{}}
	docx := zipBytes(t, map[string]string{"word/document.xml": `<w:document xmlns:w="w"><w:body><w:p><w:r><w:t>Warranty terms: two years</w:t></w:r></w:p></w:body></w:document>`})
	add := func(x *fdFile) { f.files[x.id] = x }
	const t0 = "2026-01-01T10:00:00.000Z"
	add(&fdFile{id: dRoot, name: "Handbook", mime: mimeGFolder, modified: t0, shared: true})
	add(&fdFile{id: dDoc, name: "Policy", mime: mimeGDoc, parent: dRoot, modified: t0, md: "# Policy\n\nRefunds within 14 days.", plain: "Policy\n\nRefunds within 14 days (plain)."})
	add(&fdFile{id: dSheet, name: "Prices", mime: mimeGSheet, parent: dRoot, modified: t0, csv: "item,price\ncoffee,100\ntea,80\n"})
	add(&fdFile{id: dSlides, name: "Deck", mime: mimeGSlides, parent: dRoot, modified: t0, plain: "Quarterly plan\nHire two engineers"})
	add(&fdFile{id: dTxt, name: "notes.txt", mime: "text/plain", parent: dRoot, modified: t0, md5: "md5-notes-1", data: []byte("Notes about delivery times.")})
	add(&fdFile{id: dDocx, name: "manual.docx", mime: "application/vnd.openxmlformats-officedocument.wordprocessingml.document", parent: dRoot, modified: t0, md5: "md5-docx-1", data: docx})
	add(&fdFile{id: dPNG, name: "picture.png", mime: "image/png", parent: dRoot, modified: t0, md5: "x", data: []byte("png")})
	add(&fdFile{id: dForm, name: "Survey", mime: "application/vnd.google-apps.form", parent: dRoot, modified: t0})
	add(&fdFile{id: dHuge, name: "huge.pdf", mime: "application/pdf", parent: dRoot, modified: t0, md5: "h", size: "999999999999"})
	add(&fdFile{id: "shortcut000001", name: "Link", mime: mimeGShortcut, parent: dRoot, modified: t0})
	add(&fdFile{id: dSub, name: "Sub", mime: mimeGFolder, parent: dRoot, modified: t0})
	add(&fdFile{id: dDeep, name: "deep.md", mime: "text/markdown", parent: dSub, modified: t0, md5: "md5-deep", data: []byte("# Deep\n\nDeep file about warranty.")})
	add(&fdFile{id: dArch, name: "Archive", mime: mimeGFolder, parent: dRoot, modified: t0})
	add(&fdFile{id: dOld, name: "old-report.txt", mime: "text/plain", parent: dArch, modified: t0, md5: "md5-old", data: []byte("Old report.")})
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// keyJSON is what a person pastes: the service-account key file.
func (f *fakeDrive) keyJSON() string {
	der, _ := x509.MarshalPKCS8PrivateKey(f.priv)
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	b, _ := json.Marshal(map[string]string{"type": "service_account", "project_id": "proj", "private_key_id": "kid1",
		"private_key": string(pemKey), "client_email": f.email, "token_uri": f.srv.URL + "/token"})
	return string(b)
}

func (f *fakeDrive) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/token" {
		f.token(w, r)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !f.tokens[auth] {
		jsonErr(w, 401, "authError", "Invalid Credentials")
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/drive/v3/files")
	q := r.URL.Query()
	switch {
	case p == "":
		f.hits["list"]++
		if f.failList {
			jsonErr(w, 500, "backendError", "boom")
			return
		}
		var out []obj
		query := q.Get("q")
		if m := regexp.MustCompile(`'([^']+)' in parents`).FindStringSubmatch(query); m != nil {
			for _, x := range f.files {
				if x.parent == m[1] {
					out = append(out, f.meta(x))
				}
			}
		} else if strings.Contains(query, "sharedWithMe") {
			for _, x := range f.files {
				if x.shared {
					out = append(out, f.meta(x))
				}
			}
		}
		json.NewEncoder(w).Encode(obj{"files": out})
	default:
		id := strings.Trim(strings.TrimSuffix(p, "/export"), "/")
		x, ok := f.files[id]
		if !ok {
			jsonErr(w, 404, "notFound", "File not found: "+id)
			return
		}
		switch {
		case strings.HasSuffix(p, "/export"):
			f.hits["export"]++
			if f.limited > 0 {
				f.limited--
				w.Header().Set("Retry-After", "0")
				jsonErr(w, 403, "rateLimitExceeded", "Rate Limit Exceeded")
				return
			}
			switch q.Get("mimeType") {
			case "text/markdown":
				if x.md == "" || f.noMarkdown {
					jsonErr(w, 400, "invalidArgument", "Export only supports Docs Editors files in these formats")
					return
				}
				w.Write([]byte(x.md))
			case "text/plain":
				w.Write([]byte(x.plain))
			case "text/csv":
				w.Write([]byte(x.csv))
			default:
				jsonErr(w, 400, "invalidArgument", "unsupported export")
			}
		case q.Get("alt") == "media":
			f.hits["media"]++
			w.Write(x.data)
		default:
			f.hits["get"]++
			json.NewEncoder(w).Encode(f.meta(x))
		}
	}
}

func (f *fakeDrive) meta(x *fdFile) obj {
	return obj{"id": x.id, "name": x.name, "mimeType": x.mime, "modifiedTime": x.modified, "md5Checksum": x.md5, "size": x.size,
		"webViewLink": "https://drive.google.com/file/d/" + x.id + "/view"}
}

func jsonErr(w http.ResponseWriter, status int, reason, msg string) {
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(obj{"error": obj{"code": status, "message": msg, "errors": []obj{{"reason": reason}}}})
}

// token checks the signed assertion like Google would.
func (f *fakeDrive) token(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokenCalls++
	r.ParseForm()
	parts := strings.Split(r.PostForm.Get("assertion"), ".")
	fail := func(msg string) {
		w.WriteHeader(400)
		json.NewEncoder(w).Encode(obj{"error": "invalid_grant", "error_description": msg})
	}
	if r.PostForm.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || len(parts) != 3 || f.rejectKey {
		fail("Invalid JWT")
		return
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(&f.priv.PublicKey, crypto.SHA256, sum[:], sig) != nil {
		fail("Invalid JWT Signature.")
		return
	}
	var head, claims map[string]any
	h, _ := base64.RawURLEncoding.DecodeString(parts[0])
	c, _ := base64.RawURLEncoding.DecodeString(parts[1])
	json.Unmarshal(h, &head)
	json.Unmarshal(c, &claims)
	if head["alg"] != "RS256" || claims["iss"] != f.email || claims["scope"] != gdriveScope || claims["aud"] != f.srv.URL+"/token" {
		f.badJWT = fmt.Sprintf("%v %v", head, claims)
		fail("bad claims")
		return
	}
	tok := fmt.Sprintf("at-%d", f.tokenCalls)
	f.tokens[tok] = true
	json.NewEncoder(w).Encode(obj{"access_token": tok, "expires_in": 3600, "token_type": "Bearer"})
}

func (f *fakeDrive) set(id string, fn func(*fdFile)) {
	f.mu.Lock()
	fn(f.files[id])
	f.mu.Unlock()
}

func (f *fakeDrive) remove(id string) {
	f.mu.Lock()
	delete(f.files, id)
	f.mu.Unlock()
}

func (f *fakeDrive) expireTokens() {
	f.mu.Lock()
	f.tokens = map[string]bool{}
	f.mu.Unlock()
}

func driveEnv(t *testing.T) (*srcEnv, *fakeDrive) {
	d := newFakeDrive(t)
	e := setupSourcesOpts(t, true, SourceOptions{GDriveURL: d.srv.URL})
	return e, d
}

func (e *srcEnv) addDrive(t *testing.T, lib string, d *fakeDrive, cfg string) *Source {
	t.Helper()
	key := d.keyJSON()
	src, err := e.s.CreateSource(context.Background(), e.orbit, lib, "editor", SourceInput{Kind: "gdrive", Token: &key, Config: json.RawMessage(cfg)})
	if err != nil {
		t.Fatal(err)
	}
	return e.waitSource(t, lib, src.ID)
}

func docsByName(docs []Document) map[string]Document {
	out := map[string]Document{}
	for _, d := range docs {
		out[d.Name] = d
	}
	return out
}

func TestGDriveSyncAndIncrementalUpdates(t *testing.T) {
	e, d := driveEnv(t)
	lib := e.library(t)
	ctx := context.Background()
	// A folder link, as pasted from the browser.
	src := e.addDrive(t, lib, d, `{"folders": ["https://drive.google.com/drive/folders/`+dRoot+`?usp=sharing"]}`)
	if src.Status != "idle" || src.Error != "" {
		t.Fatalf("sync: %s %s", src.Status, src.Error)
	}
	if d.badJWT != "" {
		t.Fatalf("bad assertion: %s", d.badJWT)
	}
	// doc, sheet, slides, txt, docx, deep.md and the archive file; png, form, shortcut, huge are skipped.
	want := SyncResult{Added: 7, Skipped: 4}
	if src.Result != want {
		t.Fatalf("result %+v, want %+v", src.Result, want)
	}
	if d.tokenCalls != 2 { // one to check the key when the source was added, one for the sync, then cached
		t.Fatalf("access token asked %d times, want 2", d.tokenCalls)
	}
	docs := e.wait(t, lib)
	by := docsByName(docs)
	for _, name := range []string{"Policy", "Prices.csv", "Deck", "notes.txt", "manual.docx", "deep.md", "old-report.txt"} {
		x, ok := by[name]
		if !ok || x.Status != "ready" || x.Passages == 0 {
			t.Fatalf("document %q: %+v (all: %v)", name, x, sortedKeys(byURL(docs)))
		}
		if x.Metadata["source"] != "gdrive" || x.Metadata["edited_at"] != "2026-01-01T10:00:00.000Z" || x.Metadata["title"] != name ||
			!strings.HasPrefix(x.SourceURL, "https://drive.google.com/file/d/") || x.Metadata["mime"] == "" {
			t.Fatalf("metadata of %q: %v url %q", name, x.Metadata, x.SourceURL)
		}
	}
	if got := e.text(t, by["Policy"]); !strings.Contains(got, "# Policy") || !strings.Contains(got, "Refunds within 14 days.") {
		t.Fatalf("doc text: %q", got)
	}
	if got := e.text(t, by["Prices.csv"]); !strings.HasPrefix(got, "item,price") {
		t.Fatalf("sheet stored as %q", got)
	}
	if got := e.text(t, by["manual.docx"]); !strings.HasPrefix(got, "PK") {
		t.Fatal("docx must be stored as the original file")
	}
	// The extracted words are searchable: the docx went through extraction by its real name.
	res, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib}, Query{Text: "warranty", Mode: "keyword"})
	if err != nil || len(res.Hits) < 2 {
		t.Fatalf("search: %+v %v", res, err)
	}
	// Nothing secret is returned.
	out, _ := json.Marshal(src)
	if bytes.Contains(out, []byte("PRIVATE KEY")) || bytes.Contains(out, []byte("kid1")) || !src.HasToken || !bytes.Contains(out, []byte(d.email)) {
		t.Fatalf("source json: %s", out)
	}
	var cfg GDriveConfig
	json.Unmarshal(src.Config, &cfg)
	if cfg.ServiceAccount != d.email || len(cfg.Folders) != 1 || cfg.Folders[0] != dRoot {
		t.Fatalf("config: %+v", cfg)
	}

	// Second sync without changes downloads nothing.
	exports, media := d.count("export"), d.count("media")
	src = e.sync(t, lib, src.ID)
	if src.Result.Unchanged != 7 || src.Result.Added != 0 || src.Result.Updated != 0 || src.Result.Removed != 0 {
		t.Fatalf("resync: %+v", src.Result)
	}
	if d.count("export") != exports || d.count("media") != media {
		t.Fatal("unchanged files were read again")
	}

	// An edited doc is exported again; a touched file with the same md5 is not downloaded;
	// a changed file is; a file removed from Drive disappears.
	d.set(dDoc, func(x *fdFile) { x.modified = "2026-02-01T10:00:00.000Z"; x.md = "# Policy\n\nRefunds within 30 days." })
	d.set(dTxt, func(x *fdFile) { x.modified = "2026-02-01T10:00:00.000Z" }) // same md5
	d.set(dDocx, func(x *fdFile) {
		x.modified, x.md5 = "2026-02-01T10:00:00.000Z", "md5-docx-2"
		x.data = zipBytes(t, map[string]string{"word/document.xml": `<w:document xmlns:w="w"><w:body><w:p><w:r><w:t>Warranty terms: three years</w:t></w:r></w:p></w:body></w:document>`})
	})
	d.remove(dOld)
	exports, media = d.count("export"), d.count("media")
	src = e.sync(t, lib, src.ID)
	if src.Result.Updated != 2 || src.Result.Removed != 1 || src.Result.Unchanged != 4 || src.Result.Failed != 0 {
		t.Fatalf("incremental sync: %+v", src.Result)
	}
	if d.count("export")-exports != 1 || d.count("media")-media != 1 {
		t.Fatalf("exports %d, downloads %d; want 1 and 1", d.count("export")-exports, d.count("media")-media)
	}
	by = docsByName(e.wait(t, lib))
	if _, ok := by["old-report.txt"]; ok || len(by) != 6 {
		t.Fatalf("documents after removal: %v", len(by))
	}
	if got := e.text(t, by["Policy"]); !strings.Contains(got, "30 days") {
		t.Fatalf("updated doc: %q", got)
	}
	if by["notes.txt"].Metadata["edited_at"] != "2026-02-01T10:00:00.000Z" {
		t.Fatalf("touched file kept the old time: %v", by["notes.txt"].Metadata)
	}
}

func TestGDriveFiltersDepthAndSharedWithMe(t *testing.T) {
	e, d := driveEnv(t)
	lib := e.library(t)
	// Exclude a folder and a type by name; include only some names.
	src := e.addDrive(t, lib, d, `{"folders": ["`+dRoot+`"], "exclude": ["archive", "*.docx", "Prices*"], "include": ["*.txt", "*.md", "Policy"]}`)
	by := docsByName(e.wait(t, lib))
	var names []string
	for n := range by {
		names = append(names, n)
	}
	if len(by) != 3 || by["notes.txt"].ID == "" || by["deep.md"].ID == "" || by["Policy"].ID == "" {
		t.Fatalf("filtered documents: %v (%+v)", names, src.Result)
	}
	// Depth 0: only the files of the folder itself.
	lib2 := e.library(t)
	e.addDrive(t, lib2, d, `{"folders": ["`+dRoot+`"], "max_depth": 0}`)
	by = docsByName(e.wait(t, lib2))
	if _, ok := by["deep.md"]; ok || by["notes.txt"].ID == "" {
		t.Fatalf("depth 0 read subfolders: %d documents", len(by))
	}
	// max_pages caps the number of files.
	lib3 := e.library(t)
	e.addDrive(t, lib3, d, `{"folders": ["`+dRoot+`"], "max_pages": 2}`)
	if n := len(e.wait(t, lib3)); n != 2 {
		t.Fatalf("max_pages 2 gave %d documents", n)
	}
	// No folders: everything shared with the service account.
	lib4 := e.library(t)
	e.addDrive(t, lib4, d, `{}`)
	if n := len(e.wait(t, lib4)); n != 7 {
		t.Fatalf("shared with me gave %d documents", n)
	}
}

func TestGDriveErrorsKeepDocuments(t *testing.T) {
	e, d := driveEnv(t)
	lib := e.library(t)
	src := e.addDrive(t, lib, d, `{"folders": ["`+dRoot+`"]}`)
	before := len(e.wait(t, lib))
	if before != 7 {
		t.Fatalf("%d documents", before)
	}
	check := func(name, code string) {
		t.Helper()
		got := e.sync(t, lib, src.ID)
		if got.Status != "error" || !strings.HasPrefix(got.Error, code+":") {
			t.Fatalf("%s: status %s error %q, want %s", name, got.Status, got.Error, code)
		}
		if n := len(e.wait(t, lib)); n != before {
			t.Fatalf("%s: a failed sync left %d documents of %d", name, n, before)
		}
	}
	// The folder is not shared with the service account (Drive answers 404).
	cfg := json.RawMessage(`{"folders": ["folderNotShared1"]}`)
	if _, err := e.s.UpdateSource(context.Background(), e.orbit, lib, src.ID, "editor", SourceInput{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	got := e.sync(t, lib, src.ID)
	if got.Status != "error" || !strings.HasPrefix(got.Error, "gdrive_not_shared:") || !strings.Contains(got.Error, d.email) {
		t.Fatalf("not shared: %s %q", got.Status, got.Error)
	}
	if n := len(e.wait(t, lib)); n != before {
		t.Fatalf("not shared removed documents: %d", n)
	}
	e.s.UpdateSource(context.Background(), e.orbit, lib, src.ID, "editor", SourceInput{Config: json.RawMessage(`{"folders": ["` + dRoot + `"]}`)})

	// Google answers 500 while listing: nothing is removed.
	d.mu.Lock()
	d.failList = true
	d.mu.Unlock()
	check("list down", "gdrive_unavailable")
	d.mu.Lock()
	d.failList = false
	d.rejectKey = true
	d.mu.Unlock()
	check("rejected key", "gdrive_unauthorized")
	d.mu.Lock()
	d.rejectKey = false
	d.mu.Unlock()

	// A token revoked in the middle of a sync is renewed once.
	d.expireTokens()
	got = e.sync(t, lib, src.ID)
	if got.Status != "idle" {
		t.Fatalf("after a rejected token: %s %s", got.Status, got.Error)
	}

	// Rate limit: the sync waits and goes on.
	d.set(dDoc, func(x *fdFile) { x.modified = "2026-03-01T00:00:00.000Z"; x.md = "# Policy\n\nRefunds within 60 days." })
	d.mu.Lock()
	d.limited = 2
	d.mu.Unlock()
	start := time.Now()
	got = e.sync(t, lib, src.ID)
	if got.Status != "idle" || got.Result.Updated != 1 || got.Result.Failed != 0 {
		t.Fatalf("rate limited sync: %s %s %+v", got.Status, got.Error, got.Result)
	}
	if time.Since(start) > 20*time.Second {
		t.Fatal("rate limit wait too long")
	}
}

func TestGDriveMarkdownFallbackToPlainText(t *testing.T) {
	e, d := driveEnv(t)
	d.noMarkdown = true
	lib := e.library(t)
	e.addDrive(t, lib, d, `{"folders": ["`+dRoot+`"], "include": ["Policy"]}`)
	by := docsByName(e.wait(t, lib))
	if got := e.text(t, by["Policy"]); !strings.Contains(got, "(plain)") {
		t.Fatalf("doc text: %q", got)
	}
}

func TestGDriveKeyValidationPreviewAndToken(t *testing.T) {
	e, d := driveEnv(t)
	lib := e.library(t)
	ctx := context.Background()
	for name, key := range map[string]string{
		"empty": "", "not json": "-----BEGIN PRIVATE KEY-----", "wrong type": `{"type":"authorized_user"}`,
		"no pem": `{"type":"service_account","client_email":"a@b.c","private_key":"nope"}`,
	} {
		key := key
		var ve *identity.ValidationError
		_, err := e.s.CreateSource(ctx, e.orbit, lib, "editor", SourceInput{Kind: "gdrive", Token: &key})
		if !errors.As(err, &ve) {
			t.Fatalf("%s: want a validation error, got %v", name, err)
		}
		if strings.Contains(err.Error(), "BEGIN PRIVATE KEY") {
			t.Fatalf("%s: the error repeats the key", name)
		}
	}
	// Bad folder.
	key := d.keyJSON()
	var ve *identity.ValidationError
	if _, err := e.s.CreateSource(ctx, e.orbit, lib, "editor", SourceInput{Kind: "gdrive", Token: &key, Config: json.RawMessage(`{"folders":["https://example.com/x"]}`)}); !errors.As(err, &ve) {
		t.Fatalf("foreign link: %v", err)
	}
	// Google rejects the key: the source is not created.
	d.mu.Lock()
	d.rejectKey = true
	d.mu.Unlock()
	_, err := e.s.CreateSource(ctx, e.orbit, lib, "editor", SourceInput{Kind: "gdrive", Token: &key})
	var se *SourceError
	if !errors.As(err, &se) || se.Code != "gdrive_unauthorized" {
		t.Fatalf("rejected key: %v", err)
	}
	d.mu.Lock()
	d.rejectKey = false
	d.mu.Unlock()
	if list, _ := e.s.ListSources(ctx, e.orbit, lib, "owner"); len(list) != 0 {
		t.Fatal("a rejected key left a source")
	}
	// Viewers cannot preview.
	if _, err := e.s.PreviewSource(ctx, e.orbit, lib, "viewer", SourceInput{Kind: "gdrive", Token: &key}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer preview: %v", err)
	}
	p, err := e.s.PreviewSource(ctx, e.orbit, lib, "editor", SourceInput{Kind: "gdrive", Token: &key, Config: json.RawMessage(`{"folders":["` + dRoot + `"]}`)})
	if err != nil || p.ServiceAccount != d.email || len(p.Files) != 7 {
		t.Fatalf("preview: %+v %v", p, err)
	}
	// An unshared folder: the error says whom to share with.
	_, err = e.s.PreviewSource(ctx, e.orbit, lib, "editor", SourceInput{Kind: "gdrive", Token: &key, Config: json.RawMessage(`{"folders":["unknownFolder01"]}`)})
	if !errors.As(err, &se) || se.Code != "gdrive_not_shared" || !strings.Contains(se.Message, d.email) {
		t.Fatalf("preview of an unshared folder: %v", err)
	}
	// The key is bound to its row: it opens only under its own source id.
	src := e.addDrive(t, lib, d, `{"folders":["`+dRoot+`"]}`)
	var sealed []byte
	e.db.R.QueryRow(`SELECT secret_sealed FROM library_sources WHERE id = ?`, src.ID).Scan(&sealed)
	if bytes.Contains(sealed, []byte("PRIVATE KEY")) {
		t.Fatal("the key is stored in the clear")
	}
	dek, _ := e.s.dek(ctx, e.orbit)
	if _, err := e.keys.Decrypt(dek, sealed, sourceAD("other")); err == nil {
		t.Fatal("sealed key opened with the wrong source id")
	}
	// A new key can be set later; kind cannot change.
	if _, err := e.s.UpdateSource(ctx, e.orbit, lib, src.ID, "editor", SourceInput{Token: &key}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.UpdateSource(ctx, e.orbit, lib, src.ID, "editor", SourceInput{Kind: "web"}); err == nil {
		t.Fatal("kind changed")
	}
}

// The cached access token is reused until it is about to expire.
func TestGDriveAccessTokenCache(t *testing.T) {
	e, d := driveEnv(t)
	g, err := e.s.gdrive(d.keyJSON())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, err := g.accessToken(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := g.accessToken(ctx, false); b != a || d.tokenCalls != 1 {
		t.Fatalf("token not cached: %d calls", d.tokenCalls)
	}
	e.now.add(30 * time.Minute)
	if b, _ := g.accessToken(ctx, false); b != a {
		t.Fatal("token renewed too early")
	}
	e.now.add(30 * time.Minute) // within a minute of its end
	b, err := g.accessToken(ctx, false)
	if err != nil || b == a || d.tokenCalls != 2 {
		t.Fatalf("token not renewed: %q %v, %d calls", b, err, d.tokenCalls)
	}
}

func TestGDriveTokenURLOverride(t *testing.T) {
	d := newFakeDrive(t)
	// The key points at a dead address; the override wins (a proxy, tests).
	var key map[string]string
	json.Unmarshal([]byte(d.keyJSON()), &key)
	key["token_uri"] = "http://127.0.0.1:1/token"
	raw, _ := json.Marshal(key)
	e := setupSourcesOpts(t, true, SourceOptions{GDriveURL: d.srv.URL, GoogleTokenURL: d.srv.URL + "/token"})
	lib := e.library(t)
	k := string(raw)
	src, err := e.s.CreateSource(context.Background(), e.orbit, lib, "editor", SourceInput{Kind: "gdrive", Token: &k, Config: json.RawMessage(`{"folders":["` + dRoot + `"]}`)})
	if err != nil {
		t.Fatal(err)
	}
	if got := e.waitSource(t, lib, src.ID); got.Status != "idle" || got.Result.Added != 7 {
		t.Fatalf("sync: %s %s %+v", got.Status, got.Error, got.Result)
	}
}

func TestGDriveBlockedWithoutPrivateEgress(t *testing.T) {
	d := newFakeDrive(t)
	e := setupSourcesOpts(t, false, SourceOptions{GDriveURL: d.srv.URL})
	lib := e.library(t)
	key := d.keyJSON()
	_, err := e.s.CreateSource(context.Background(), e.orbit, lib, "editor", SourceInput{Kind: "gdrive", Token: &key})
	var se *SourceError
	if !errors.As(err, &se) || se.Code != "egress_blocked" {
		t.Fatalf("private address: %v", err)
	}
}

func TestDriveFolderID(t *testing.T) {
	for in, want := range map[string]string{
		"https://drive.google.com/drive/folders/1AbCdEfGh_ijk-LMN?usp=sharing": "1AbCdEfGh_ijk-LMN",
		"https://drive.google.com/drive/u/0/folders/1AbCdEfGh_ijk-LMN":         "1AbCdEfGh_ijk-LMN",
		"https://drive.google.com/file/d/1AbCdEfGh_ijk-LMN/view":               "1AbCdEfGh_ijk-LMN",
		"https://drive.google.com/open?id=1AbCdEfGh_ijk-LMN":                   "1AbCdEfGh_ijk-LMN",
		"https://docs.google.com/document/d/1AbCdEfGh_ijk-LMN/edit":            "1AbCdEfGh_ijk-LMN",
		"1AbCdEfGh_ijk-LMN": "1AbCdEfGh_ijk-LMN",
		"https://evil.example/drive/folders/1AbCdEfGh_ijk-LMN": "",
		"short": "", "a b c d e f g h": "",
	} {
		got, ok := driveFolderID(in)
		if got != want || ok != (want != "") {
			t.Errorf("driveFolderID(%q) = %q, %v", in, got, ok)
		}
	}
	_ = url.Values{}
}
