package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"

	"mercury/internal/billing"
	"mercury/internal/blob"
	"mercury/internal/filescan"
	"mercury/internal/flow"
	"mercury/internal/logarchive"
)

func testPNG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 16, 16))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func (e *env) anon() *env {
	jar, _ := cookiejar.New(nil)
	return &env{srv: e.srv, client: &http.Client{Jar: jar}, db: e.db}
}

// get is a plain GET with headers, without decoding the body.
func (e *env) get(t *testing.T, path string, headers ...string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest("GET", e.srv.URL+path, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func (e *env) getAs(t *testing.T, path, token string) (*http.Response, []byte) {
	t.Helper()
	return e.get(t, path, "Authorization", "Bearer "+token)
}

func orbitIDOf(orbit string) string { return orbit[strings.LastIndex(orbit, "/")+1:] }

func auditActions(t *testing.T, e *env, orbit, tok, pattern string) map[string]int {
	t.Helper()
	_, au := e.do(t, "GET", orbit+"/audit?action="+pattern+"&limit=100", tok, nil)
	seen := map[string]int{}
	for _, x := range au["data"].([]any) {
		seen[x.(map[string]any)["action"].(string)]++
	}
	return seen
}

func brandEnv(t *testing.T, more ...func(*Deps)) *env {
	t.Helper()
	store := blob.NewFS(t.TempDir())
	return newEnv(t, func(d *Deps) {
		d.Storage = store
		for _, m := range more {
			m(d)
		}
	})
}

func TestBrandingSettingsAndAccess(t *testing.T) {
	e := brandEnv(t)
	owner, orbit := e.signUp(t, "ann@example.com")
	editor := e.member(t, owner, orbit, "ed@example.com", "editor")
	eve, _ := e.signUp(t, "eve@example.com")

	resp, body := e.do(t, "GET", orbit+"/branding", owner, nil)
	if resp.StatusCode != 200 || body["name"] != "" || body["has_logo"] != false || body["can_hide_label"] != true || body["max_logo_kb"] != float64(512) {
		t.Fatalf("empty brand: %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, "GET", orbit+"/branding", editor, nil); resp.StatusCode != 200 {
		t.Fatalf("a member reads it: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "GET", orbit+"/branding", "", nil); resp.StatusCode != 401 {
		t.Fatalf("signed out: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "GET", orbit+"/branding", eve, nil); resp.StatusCode != 403 {
		t.Fatalf("a stranger: %d", resp.StatusCode)
	}
	in := map[string]any{"name": "Acme", "accent_hex": "#112233", "hide_label": false}
	if resp, _ := e.do(t, "PUT", orbit+"/branding", editor, in); resp.StatusCode != 403 {
		t.Fatalf("an editor cannot change it: %d", resp.StatusCode)
	}
	if resp, _ := e.upload(t, orbit+"/branding/logo", editor, "logo.png", testPNG(t)); resp.StatusCode != 403 {
		t.Fatalf("an editor cannot upload: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "DELETE", orbit+"/branding/logo", editor, nil); resp.StatusCode != 403 {
		t.Fatalf("an editor cannot remove: %d", resp.StatusCode)
	}
	for _, bad := range []map[string]any{{"accent_hex": "blue"}, {"accent_hex": "#12"}, {"name": strings.Repeat("x", 61)}, {"name": "<script>"}} {
		resp, body := e.do(t, "PUT", orbit+"/branding", owner, bad)
		if resp.StatusCode != 422 || errBody(body)["code"] != "validation" {
			t.Fatalf("%v: %d %v", bad, resp.StatusCode, body)
		}
	}
	resp, body = e.do(t, "PUT", orbit+"/branding", owner, in)
	if resp.StatusCode != 200 || body["name"] != "Acme" || body["accent_hex"] != "#112233" {
		t.Fatalf("save: %d %v", resp.StatusCode, body)
	}
	if got := auditActions(t, e, orbit, owner, "branding.*"); got["branding.update"] != 1 {
		t.Fatalf("audit: %v", got)
	}
}

func TestBrandingLogoUploadScanAndSVGSafety(t *testing.T) {
	e := brandEnv(t, func(d *Deps) {
		d.FileScan = filescan.New(d.DB, d.Identity, filescan.Options{ClamAddr: tinyClamd(t)})
	})
	owner, orbit := e.signUp(t, "ann@example.com")
	up := orbit + "/branding/logo"

	// A good PNG.
	resp, body := e.upload(t, up, owner, "logo.png", testPNG(t))
	if resp.StatusCode != 200 || body["has_logo"] != true || body["logo_mime"] != "image/png" || !strings.HasPrefix(body["logo_url"].(string), "/api/v1/brand/"+orbitIDOf(orbit)+"/logo?v=") {
		t.Fatalf("upload: %d %v", resp.StatusCode, body)
	}
	// The file name is not trusted: a PNG named .svg is a PNG.
	if resp, body = e.upload(t, up, owner, "logo.svg", testPNG(t)); resp.StatusCode != 200 || body["logo_mime"] != "image/png" {
		t.Fatalf("mislabelled: %d %v", resp.StatusCode, body)
	}

	// The antivirus of the file scan sees logos too.
	infected := append(testPNG(t), []byte("EICAR")...)
	resp, body = e.upload(t, up, owner, "logo.png", infected)
	wantRejected(t, "infected logo", resp, body, filescan.RuleMalware)

	// Refused: scripts in SVG, programs, other pictures, too big, empty.
	for name, bad := range map[string][]byte{
		"script.svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		"onload.svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`),
		"link.svg":   []byte(`<svg xmlns="http://www.w3.org/2000/svg"><image href="https://evil.example/x.png"/></svg>`),
		"prog.png":   append([]byte("MZ\x90\x00"), make([]byte, 300)...),
		"anim.gif":   []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"),
		"big.png":    append(testPNG(t), bytes.Repeat([]byte{0}, 513<<10)...),
		"empty.png":  {},
	} {
		resp, body := e.upload(t, up, owner, name, bad)
		er := errBody(body)
		if resp.StatusCode != 422 || (er["code"] != "validation" && er["code"] != "file_rejected") {
			t.Errorf("%s must be refused with 422: %d %v", name, resp.StatusCode, body)
		}
	}
	req, _ := http.NewRequest("POST", e.srv.URL+up, strings.NewReader(`{"x":1}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+owner)
	if r, err := e.client.Do(req); err != nil || r.StatusCode != 400 {
		t.Fatalf("not multipart: %v %v", err, r)
	}
	// The failed uploads left the good logo alone.
	if _, body = e.do(t, "GET", orbit+"/branding", owner, nil); body["logo_mime"] != "image/png" {
		t.Fatalf("still the PNG: %v", body)
	}

	// A clean SVG is accepted and served as an inert image.
	svg := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 4 4"><rect width="4" height="4" fill="#c00"/></svg>`
	if resp, body = e.upload(t, up, owner, "logo.svg", []byte(svg)); resp.StatusCode != 200 || body["logo_mime"] != "image/svg+xml" {
		t.Fatalf("svg: %d %v", resp.StatusCode, body)
	}
	pub := e.anon()
	resp, raw := pub.get(t, body["logo_url"].(string))
	h := resp.Header
	if resp.StatusCode != 200 || string(raw) != svg || h.Get("Content-Type") != "image/svg+xml" || h.Get("X-Content-Type-Options") != "nosniff" ||
		!strings.Contains(h.Get("Content-Security-Policy"), "default-src 'none'") || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox") ||
		strings.Contains(h.Get("Content-Disposition"), "attachment") || h.Get("Cross-Origin-Resource-Policy") != "cross-origin" {
		t.Fatalf("svg response: %d %v", resp.StatusCode, h)
	}
	if !strings.Contains(h.Get("Cache-Control"), "immutable") {
		t.Fatalf("the hashed address caches for good: %q", h.Get("Cache-Control"))
	}

	// Remove it: the public address is gone.
	if resp, body = e.do(t, "DELETE", up, owner, nil); resp.StatusCode != 200 || body["has_logo"] != false {
		t.Fatalf("remove: %d %v", resp.StatusCode, body)
	}
	if resp, _ = pub.get(t, "/api/v1/brand/"+orbitIDOf(orbit)+"/logo"); resp.StatusCode != 404 {
		t.Fatalf("no logo: %d", resp.StatusCode)
	}
	got := auditActions(t, e, orbit, owner, "branding.*")
	if got["branding.logo_set"] != 3 || got["branding.logo_remove"] != 1 {
		t.Fatalf("audit: %v", got)
	}
}

func TestBrandingPublicServingAndETag(t *testing.T) {
	e := brandEnv(t)
	owner, orbit := e.signUp(t, "ann@example.com")
	oid := orbitIDOf(orbit)
	pub := e.anon() // no sign-in at all

	// An orbit with no brand still answers, and says so with an ETag.
	resp, raw := pub.get(t, "/api/v1/brand/"+oid)
	if resp.StatusCode != 200 || resp.Header.Get("ETag") == "" || !strings.Contains(resp.Header.Get("Cache-Control"), "max-age") || strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
		t.Fatalf("empty: %d %v %s", resp.StatusCode, resp.Header, raw)
	}
	e.do(t, "PUT", orbit+"/branding", owner, map[string]any{"name": "Acme", "accent_hex": "#0a0b0c", "hide_label": true})
	e.upload(t, orbit+"/branding/logo", owner, "l.png", testPNG(t))

	resp, raw = pub.get(t, "/api/v1/brand/"+oid)
	tag := resp.Header.Get("ETag")
	if resp.StatusCode != 200 || tag == "" || !strings.Contains(string(raw), `"name":"Acme"`) || !strings.Contains(string(raw), `"accent_hex":"#0a0b0c"`) ||
		!strings.Contains(string(raw), `"hide_label":true`) || !strings.Contains(string(raw), "/logo?v=") {
		t.Fatalf("brand: %d %s", resp.StatusCode, raw)
	}
	// Revalidation: same tag, 304 and no body; a changed brand has a new tag.
	resp, raw = pub.get(t, "/api/v1/brand/"+oid, "If-None-Match", tag)
	if resp.StatusCode != 304 || len(raw) != 0 {
		t.Fatalf("conditional: %d %q", resp.StatusCode, raw)
	}
	if resp, _ = pub.get(t, "/api/v1/brand/"+oid, "If-None-Match", `"other"`); resp.StatusCode != 200 {
		t.Fatalf("other tag: %d", resp.StatusCode)
	}
	time.Sleep(2 * time.Millisecond)
	e.do(t, "PUT", orbit+"/branding", owner, map[string]any{"name": "Acme 2", "accent_hex": "#0a0b0c", "hide_label": true})
	resp, _ = pub.get(t, "/api/v1/brand/"+oid, "If-None-Match", tag)
	if resp.StatusCode != 200 || resp.Header.Get("ETag") == tag {
		t.Fatalf("an edit changes the tag: %d %q", resp.StatusCode, resp.Header.Get("ETag"))
	}

	// The logo: bytes, type, ETag and 304.
	_, body := e.do(t, "GET", orbit+"/branding", owner, nil)
	logo := body["logo_url"].(string)
	resp, raw = pub.get(t, logo)
	sum := sha256.Sum256(raw)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/png" || resp.Header.Get("ETag") != `"`+hex.EncodeToString(sum[:])+`"` ||
		!bytes.Equal(raw, testPNG(t)) || resp.Header.Get("Content-Length") == "" {
		t.Fatalf("logo: %d %v", resp.StatusCode, resp.Header)
	}
	if resp, raw = pub.get(t, logo, "If-None-Match", resp.Header.Get("ETag")); resp.StatusCode != 304 || len(raw) != 0 {
		t.Fatalf("logo 304: %d", resp.StatusCode)
	}
	// An address without the hash revalidates instead of caching for a year.
	resp, _ = pub.get(t, "/api/v1/brand/"+oid+"/logo")
	if resp.StatusCode != 200 || strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("unhashed: %d %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	// An unknown orbit id learns nothing.
	if resp, _ = pub.get(t, "/api/v1/brand/nope/logo"); resp.StatusCode != 404 {
		t.Fatalf("unknown orbit logo: %d", resp.StatusCode)
	}
	resp, raw = pub.get(t, "/api/v1/brand/nope")
	if resp.StatusCode != 200 || strings.Contains(string(raw), `"name"`) {
		t.Fatalf("unknown orbit brand: %d %s", resp.StatusCode, raw)
	}
}

func TestBrandingOnPublicPagePrecedence(t *testing.T) {
	e := brandEnv(t)
	tok, orbit, id, code := publishedAssistant(t, e)
	e.do(t, "PUT", orbit+"/branding", tok, map[string]any{"name": "Acme", "accent_hex": "#0a0b0c", "hide_label": true})
	e.upload(t, orbit+"/branding/logo", tok, "l.png", testPNG(t))
	app := orbit + "/apps/" + id
	visitor := e.anon()
	brand := func() map[string]any {
		t.Helper()
		resp, body := visitor.do(t, "GET", "/api/v1/public/"+code, "", nil)
		b, _ := body["brand"].(map[string]any)
		if resp.StatusCode != 200 || b == nil {
			t.Fatalf("page info: %d %v", resp.StatusCode, body)
		}
		return b
	}

	// The orbit's brand applies to an app that set nothing.
	b := brand()
	if b["name"] != "Acme" || b["accent_hex"] != "#0a0b0c" || b["hide_label"] != true || b["logo_url"] == nil {
		t.Fatalf("orbit brand on the page: %v", b)
	}
	// The app's own colour and icon win over the orbit's colour and logo.
	e.do(t, "PUT", app+"/site", tok, map[string]any{"accent": "ocean", "icon": "🛟", "branding": true})
	b = brand()
	if b["accent_hex"] != nil || b["logo_url"] != nil || b["name"] != "Acme" {
		t.Fatalf("app overrides: %v", b)
	}
	// An orbit that shows the label: it shows, until the app turns it off.
	e.do(t, "PUT", orbit+"/branding", tok, map[string]any{"name": "Acme", "hide_label": false})
	if brand()["hide_label"] != false {
		t.Fatal("both show: the label shows")
	}
	e.do(t, "PUT", app+"/site", tok, map[string]any{"accent": "ocean", "branding": false})
	if brand()["hide_label"] != true {
		t.Fatal("the app's switch wins")
	}
}

func TestBrandingPlanGate(t *testing.T) {
	e := brandEnv(t, func(d *Deps) {
		d.Billing = billing.New(d.DB, nil, billing.Options{OperatorEmails: []string{"ops@example.com"}})
	})
	ops, _ := e.signUp(t, "ops@example.com")
	owner, orbit := e.signUp(t, "ann@example.com")
	oid := orbitIDOf(orbit)
	free := e.makePlan(t, ops, map[string]any{"name": "Free", "public_pages": true, "hide_branding": false})
	paid := e.makePlan(t, ops, map[string]any{"name": "Paid", "public_pages": true, "hide_branding": true})
	setPlan := func(id string) {
		t.Helper()
		if resp, body := e.do(t, "PUT", "/api/v1/operator/orbits/"+oid+"/plan", ops, map[string]any{"plan_id": id}); resp.StatusCode != 204 {
			t.Fatalf("set plan: %d %v", resp.StatusCode, body)
		}
	}

	setPlan(free)
	_, body := e.do(t, "GET", orbit+"/branding", owner, nil)
	if body["can_hide_label"] != false {
		t.Fatalf("the free plan cannot hide: %v", body)
	}
	resp, body := e.do(t, "PUT", orbit+"/branding", owner, map[string]any{"name": "Acme", "hide_label": true})
	er := errBody(body)
	if resp.StatusCode != 402 || er["code"] != "plan_limit" || er["limit"] != "hide_branding" {
		t.Fatalf("gate: %d %v", resp.StatusCode, body)
	}
	// Everything else is free for everyone.
	if resp, body = e.do(t, "PUT", orbit+"/branding", owner, map[string]any{"name": "Acme", "accent_hex": "#123456", "hide_label": false}); resp.StatusCode != 200 {
		t.Fatalf("name and colour need no plan: %d %v", resp.StatusCode, body)
	}
	if resp, body = e.upload(t, orbit+"/branding/logo", owner, "l.png", testPNG(t)); resp.StatusCode != 200 {
		t.Fatalf("logo needs no plan: %d %v", resp.StatusCode, body)
	}

	setPlan(paid)
	if resp, body = e.do(t, "PUT", orbit+"/branding", owner, map[string]any{"name": "Acme", "hide_label": true}); resp.StatusCode != 200 || body["can_hide_label"] != true {
		t.Fatalf("a paid plan may: %d %v", resp.StatusCode, body)
	}
	pub := e.anon()
	if _, b := pub.do(t, "GET", "/api/v1/brand/"+oid, "", nil); b["hide_label"] != true {
		t.Fatalf("public brand hides it: %v", b)
	}

	// Downgrade: the saved switch stays, but nothing is hidden any more.
	setPlan(free)
	resp, raw := pub.get(t, "/api/v1/brand/"+oid)
	if !strings.Contains(string(raw), `"hide_label":false`) {
		t.Fatalf("a downgraded plan shows the label again: %d %s", resp.StatusCode, raw)
	}
	if _, body = e.do(t, "GET", orbit+"/branding", owner, nil); body["hide_label"] != true || body["can_hide_label"] != false {
		t.Fatalf("saved value kept: %v", body)
	}
	// Saving other fields while the switch is already on is not refused.
	if resp, body = e.do(t, "PUT", orbit+"/branding", owner, map[string]any{"name": "Acme 2", "hide_label": true}); resp.StatusCode != 200 {
		t.Fatalf("unchanged switch: %d %v", resp.StatusCode, body)
	}
}

func TestPlanFormCarriesHideBranding(t *testing.T) {
	e, _ := newBillingEnv(t, "")
	ops, _ := e.signUp(t, "ops@example.com")
	// Callers that omit the switch (and plans made before it existed) allow it.
	id := e.makePlan(t, ops, map[string]any{"name": "Team"})
	_, body := e.do(t, "GET", "/api/v1/operator/plans", ops, nil)
	found := false
	for _, p := range body["data"].([]any) {
		if p.(map[string]any)["id"] == id {
			found = true
			if p.(map[string]any)["hide_branding"] != true {
				t.Fatalf("default: %v", p)
			}
		}
	}
	if !found {
		t.Fatal("plan not listed")
	}
	if resp, body := e.do(t, "PUT", "/api/v1/operator/plans/"+id, ops, map[string]any{"name": "Team", "hide_branding": false, "public_pages": true}); resp.StatusCode != 200 || body["hide_branding"] != false {
		t.Fatalf("update: %d %v", resp.StatusCode, body)
	}
}

func TestBrandingOnWaitPage(t *testing.T) {
	e := brandEnv(t, func(d *Deps) {
		d.Flows = flow.New(d.DB, d.Identity, nil, flow.Options{Log: slog.New(slog.DiscardHandler), PublicURL: "http://mercury.test"})
	})
	tok, orbit := e.signUp(t, "ann@example.com")
	_, f := e.do(t, "POST", orbit+"/flows", tok, map[string]string{"name": "Approvals", "kind": "flow"})
	path := orbit + "/flows/" + f["id"].(string)
	graph := map[string]any{"nodes": []any{
		map[string]any{"id": "start", "type": "start", "title": "Start", "position": map[string]int{}, "data": map[string]any{"inputs": []any{}}},
		map[string]any{"id": "review", "type": "human", "title": "Review", "position": map[string]int{}, "data": map[string]any{
			"title": "Approve?", "message": "m", "submit_label": "Go", "timeout_hours": 24, "on_timeout": "fail",
			"notify": map[string]any{"email": "", "telegram_chat": ""},
			"fields": []any{map[string]any{"name": "ok", "label": "OK", "type": "checkbox"}}}},
		map[string]any{"id": "end", "type": "end", "title": "End", "position": map[string]int{}, "data": map[string]any{"outputs": []any{}}},
	}, "edges": []any{
		map[string]any{"id": "e1", "source": "start", "target": "review"},
		map[string]any{"id": "e2", "source": "review", "target": "end"},
	}}
	if resp, body := e.do(t, "PATCH", path, tok, map[string]any{"graph": graph, "revision": f["revision"]}); resp.StatusCode != 200 {
		t.Fatalf("save: %d %v", resp.StatusCode, body)
	}
	e.do(t, "POST", path+"/publish", tok, map[string]any{})
	_, body := e.do(t, "POST", path+"/api-keys", tok, map[string]string{"name": "k"})
	_, body = e.do(t, "POST", "/api/v1/service/flows/run", body["secret"].(string), map[string]any{"inputs": map[string]any{}, "stream": false})
	waits, _ := body["waits"].([]any)
	if len(waits) != 1 {
		t.Fatalf("run: %v", body)
	}
	token := strings.TrimPrefix(waits[0].(map[string]any)["link"].(string), "http://mercury.test/w/")

	pub := e.anon()
	_, page := pub.do(t, "GET", "/api/v1/public/waits/"+token, "", nil)
	b, _ := page["brand"].(map[string]any)
	if page["title"] != "Approve?" || b == nil || b["hide_label"] != false || b["name"] != nil {
		t.Fatalf("unbranded orbit: %v", page)
	}
	if page["orbit_id"] != nil {
		t.Fatal("the orbit id is not sent to the visitor")
	}
	e.do(t, "PUT", orbit+"/branding", tok, map[string]any{"name": "Acme", "accent_hex": "#abcdef", "hide_label": true})
	e.upload(t, orbit+"/branding/logo", tok, "l.png", testPNG(t))
	_, page = pub.do(t, "GET", "/api/v1/public/waits/"+token, "", nil)
	b, _ = page["brand"].(map[string]any)
	if b["name"] != "Acme" || b["accent_hex"] != "#abcdef" || b["hide_label"] != true || b["logo_url"] == nil || page["status"] != "waiting" {
		t.Fatalf("branded wait page: %v", page)
	}
}

// ---- archive ----

func archiveEnv(t *testing.T) (*env, *logarchive.Service, blob.Store) {
	t.Helper()
	store := blob.NewFS(t.TempDir())
	var svc *logarchive.Service
	e := newEnv(t, func(d *Deps) {
		d.Storage = store
		svc = logarchive.New(d.DB, d.Identity, store, d.Log)
		d.LogArchive = svc
	})
	return e, svc, store
}

func seedOldMessages(t *testing.T, e *env, orbit string, days ...int) {
	t.Helper()
	oid := orbitIDOf(orbit)
	exec := func(q string, args ...any) {
		if _, err := e.db.W.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO assistants(id, orbit_id, name, config_json, created_by, created_at, updated_at) VALUES ('as1', ?, 'A', '{}', 'x', 0, 0)`, oid)
	exec(`INSERT INTO conversations(id, assistant_id, title, created_at, updated_at) VALUES ('c1', 'as1', 't', 0, 0)`)
	for i, d := range days {
		at := time.Now().UTC().AddDate(0, 0, -d)
		exec(`INSERT INTO messages(id, conversation_id, query, answer, status, created_at) VALUES (?, 'c1', 'q', 'a', 'done', ?)`, "m"+string(rune('a'+i)), at.UnixMilli())
	}
}

func TestLogArchiveOverHTTP(t *testing.T) {
	e, svc, store := archiveEnv(t)
	owner, orbit := e.signUp(t, "ann@example.com")
	admin := e.member(t, owner, orbit, "ad@example.com", "admin")
	editor := e.member(t, owner, orbit, "ed@example.com", "editor")
	base := orbit + "/log-archive"

	// Every route: signed out 401, editor 403.
	routes := [][2]string{{"GET", base}, {"PUT", base}, {"GET", base + "/files"}, {"GET", base + "/files/x/download"}, {"DELETE", base + "/files/x"}}
	for _, r := range routes {
		if resp, _ := e.do(t, r[0], r[1], "", nil); resp.StatusCode != 401 {
			t.Errorf("%s %s signed out: %d", r[0], r[1], resp.StatusCode)
		}
		if resp, _ := e.do(t, r[0], r[1], editor, map[string]any{"live_days": 30}); resp.StatusCode != 403 {
			t.Errorf("%s %s as editor: %d", r[0], r[1], resp.StatusCode)
		}
	}

	resp, body := e.do(t, "GET", base, admin, nil)
	set, _ := body["settings"].(map[string]any)
	if resp.StatusCode != 200 || set["live_days"] != float64(0) || set["archive_days"] != float64(0) {
		t.Fatalf("defaults keep everything: %d %v", resp.StatusCode, body)
	}
	if resp, body = e.do(t, "PUT", base, owner, map[string]any{"live_days": 45}); resp.StatusCode != 422 {
		t.Fatalf("bad choice: %d %v", resp.StatusCode, body)
	}
	if resp, body = e.do(t, "PUT", base, admin, map[string]any{"live_days": 30, "archive_days": 400}); resp.StatusCode != 200 {
		t.Fatalf("an admin sets it: %d %v", resp.StatusCode, body)
	}

	seedOldMessages(t, e, orbit, 40, 41, 3)
	res, err := svc.RunAll(context.Background())
	if err != nil || res.Archives != 2 {
		t.Fatalf("job: %+v %v", res, err)
	}
	var left int
	_ = e.db.R.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&left)
	if left != 1 {
		t.Fatalf("the recent message stays: %d", left)
	}

	_, body = e.do(t, "GET", base, admin, nil)
	last, _ := body["last_run"].(map[string]any)
	if last["status"] != "ok" || last["archives"] != float64(2) {
		t.Fatalf("last run: %v", body)
	}
	_, body = e.do(t, "GET", base+"/files", admin, nil)
	files, _ := body["data"].([]any)
	if len(files) != 2 {
		t.Fatalf("files: %v", body)
	}
	f0 := files[0].(map[string]any)
	if f0["state"] != "complete" || f0["messages"] != float64(1) || len(f0["sha256"].(string)) != 64 {
		t.Fatalf("file: %v", f0)
	}

	// Download: streamed gzip, headers, exact bytes, checksum, audited.
	resp, raw := e.getAs(t, base+"/files/"+f0["id"].(string)+"/download", admin)
	sum := sha256.Sum256(raw)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/gzip" || !strings.Contains(resp.Header.Get("Content-Disposition"), ".jsonl.gz") ||
		resp.Header.Get("X-Content-SHA256") != f0["sha256"] || hex.EncodeToString(sum[:]) != f0["sha256"] || int64(len(raw)) != int64(f0["size"].(float64)) {
		t.Fatalf("download: %d %v (%d bytes)", resp.StatusCode, resp.Header, len(raw))
	}
	if len(raw) < 2 || raw[0] != 0x1f || raw[1] != 0x8b {
		t.Fatal("not a gzip file")
	}
	// An archive is reachable only through its own orbit.
	_, second := e.do(t, "POST", "/api/v1/orbits", owner, map[string]string{"name": "Second"})
	if resp, _ := e.do(t, "GET", "/api/v1/orbits/"+second["id"].(string)+"/log-archive/files/"+f0["id"].(string)+"/download", owner, nil); resp.StatusCode != 404 {
		t.Fatalf("cross-orbit download: %d", resp.StatusCode)
	}

	// Delete: the owner only, with the file and the audit.
	if resp, _ = e.do(t, "DELETE", base+"/files/"+f0["id"].(string), admin, nil); resp.StatusCode != 403 {
		t.Fatalf("an admin cannot delete: %d", resp.StatusCode)
	}
	count := func() int {
		n := 0
		_ = store.List(context.Background(), "", func(string) error { n++; return nil })
		return n
	}
	before := count()
	if resp, _ = e.do(t, "DELETE", base+"/files/"+f0["id"].(string), owner, nil); resp.StatusCode != 204 {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if count() != before-1 {
		t.Fatalf("the file is removed: %d -> %d", before, count())
	}
	if resp, _ = e.do(t, "DELETE", base+"/files/"+f0["id"].(string), owner, nil); resp.StatusCode != 404 {
		t.Fatalf("twice: %d", resp.StatusCode)
	}
	if resp, _ = e.getAs(t, base+"/files/"+f0["id"].(string)+"/download", owner); resp.StatusCode != 404 {
		t.Fatalf("gone: %d", resp.StatusCode)
	}

	got := auditActions(t, e, orbit, owner, "log_archive.*")
	if got["log_archive.settings"] != 1 || got["log_archive.download"] != 1 || got["log_archive.delete"] != 1 {
		t.Fatalf("audit: %v", got)
	}
}

// ---- onboarding ----

func checklistDone(b map[string]any) string {
	var s []string
	for _, x := range b["tasks"].([]any) {
		m := x.(map[string]any)
		if m["done"] == true {
			s = append(s, m["id"].(string))
		}
	}
	return strings.Join(s, ",")
}

func TestGettingStartedChecklist(t *testing.T) {
	e := newLibraryEnv(t)
	owner, orbit := e.signUp(t, "ann@example.com")
	viewer := e.member(t, owner, orbit, "vi@example.com", "viewer")
	ob := orbit + "/onboarding"

	state := func(tok string) map[string]any {
		t.Helper()
		resp, body := e.do(t, "GET", ob, tok, nil)
		if resp.StatusCode != 200 {
			t.Fatalf("get: %d %v", resp.StatusCode, body)
		}
		return body
	}

	b := state(owner)
	if checklistDone(b) != "" || b["total"] != float64(4) || b["done"] != float64(0) || b["visible"] != true || b["state"] != "" {
		t.Fatalf("fresh orbit: %v", b)
	}
	if ids := b["tasks"].([]any); ids[0].(map[string]any)["id"] != "provider" || ids[1].(map[string]any)["id"] != "app" || ids[2].(map[string]any)["id"] != "knowledge" || ids[3].(map[string]any)["id"] != "publish" {
		t.Fatalf("order: %v", ids)
	}
	if resp, _ := e.do(t, "GET", ob, "", nil); resp.StatusCode != 401 {
		t.Fatalf("signed out: %d", resp.StatusCode)
	}

	// 1: a provider.
	llm := fakeOpenAI(t)
	_, p := e.do(t, "POST", orbit+"/providers", owner, map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "sk-test-000000", "name": "Main"})
	cred := p["provider"].(map[string]any)["id"]
	if d := checklistDone(state(owner)); d != "provider" {
		t.Fatalf("provider: %q", d)
	}
	// 2: an app (the same answer for every member).
	_, a := e.do(t, "POST", orbit+"/assistants", owner, map[string]string{"name": "Support"})
	if d := checklistDone(state(viewer)); d != "provider,app" {
		t.Fatalf("app: %q", d)
	}
	// 3: a knowledge base.
	if resp, body := e.do(t, "POST", orbit+"/libraries", owner, map[string]any{"name": "Docs"}); resp.StatusCode != 201 {
		t.Fatalf("library: %d %v", resp.StatusCode, body)
	}
	b = state(owner)
	if checklistDone(b) != "provider,app,knowledge" || b["done"] != float64(3) || b["visible"] != true {
		t.Fatalf("three of four: %v", b)
	}

	// Collapse and dismiss are per person: the viewer is not affected.
	resp, body := e.do(t, "PUT", ob, owner, map[string]string{"state": "collapsed"})
	if resp.StatusCode != 200 || body["state"] != "collapsed" || body["visible"] != true {
		t.Fatalf("collapse: %d %v", resp.StatusCode, body)
	}
	if state(viewer)["state"] != "" {
		t.Fatal("another person's card is not collapsed")
	}
	if resp, body = e.do(t, "PUT", ob, viewer, map[string]string{"state": "dismissed"}); resp.StatusCode != 200 || body["visible"] != false || body["state"] != "dismissed" {
		t.Fatalf("dismiss (a viewer may): %d %v", resp.StatusCode, body)
	}
	if state(owner)["visible"] != true || state(owner)["state"] != "collapsed" {
		t.Fatal("the owner still sees it, collapsed")
	}
	if resp, _ = e.do(t, "PUT", ob, owner, map[string]string{"state": "gone"}); resp.StatusCode != 422 {
		t.Fatalf("bad state: %d", resp.StatusCode)
	}
	// The choice is per orbit.
	_, other := e.do(t, "POST", "/api/v1/orbits", owner, map[string]string{"name": "Second"})
	_, st := e.do(t, "GET", "/api/v1/orbits/"+other["id"].(string)+"/onboarding", owner, nil)
	if st["state"] != "" || st["done"] != float64(0) {
		t.Fatalf("a second orbit starts clean: %v", st)
	}
	// Reopen.
	if _, body = e.do(t, "PUT", ob, viewer, map[string]string{"state": ""}); body["state"] != "" || body["visible"] != true {
		t.Fatalf("reopen: %v", body)
	}

	// 4: publishing finishes it, and the card hides itself for everyone.
	asst := orbit + "/assistants/" + a["id"].(string)
	e.do(t, "PUT", asst, owner, map[string]any{"name": "Support", "config": map[string]any{"prompt": "x", "credential_id": cred, "model": "tiny"}})
	e.do(t, "POST", asst+"/publish", owner, map[string]string{})
	if resp, body := e.do(t, "PUT", asst+"/public", owner, map[string]any{"enabled": true}); resp.StatusCode != 200 {
		t.Fatalf("public: %d %v", resp.StatusCode, body)
	}
	b = state(owner)
	if b["done"] != float64(4) || b["visible"] != false || checklistDone(b) != "provider,app,knowledge,publish" {
		t.Fatalf("all done: %v", b)
	}
	if state(viewer)["visible"] != false {
		t.Fatal("hidden for everyone")
	}
}

func TestChecklistPublishByAPIKey(t *testing.T) {
	e := newEnv(t)
	tok, orbit := e.signUp(t, "ann@example.com")
	_, a := e.do(t, "POST", orbit+"/assistants", tok, map[string]string{"name": "Support"})
	asst := orbit + "/assistants/" + a["id"].(string)
	if resp, body := e.do(t, "POST", asst+"/api-keys", tok, map[string]string{"name": "k"}); resp.StatusCode != 201 {
		t.Fatalf("key: %d %v", resp.StatusCode, body)
	}
	_, body := e.do(t, "GET", orbit+"/onboarding", tok, nil)
	if checklistDone(body) != "app,publish" {
		t.Fatalf("an API key counts as publishing: %v", body)
	}
}
