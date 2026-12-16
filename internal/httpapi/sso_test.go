package httpapi

import (
	"encoding/csv"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"mercury/internal/oidc"
	"mercury/internal/oidc/oidctest"
)

func ssoEnv(t *testing.T, idp *oidctest.IdP, mod func(*SSOSettings, *Deps)) *env {
	t.Helper()
	return newEnv(t, func(d *Deps) {
		d.SSO = &SSOSettings{
			Provider: oidc.New(oidc.Config{Issuer: idp.URL(), ClientID: "cid", ClientSecret: "secret",
				RedirectURL: "http://localhost/api/v1/auth/sso/callback"}, http.DefaultClient, nil),
			Name: "Fake",
		}
		if mod != nil {
			mod(d.SSO, d)
		}
	})
}

// noFollow returns a client that shares e's cookie jar but does not follow redirects.
func (e *env) noFollow() *http.Client {
	return &http.Client{Jar: e.client.Jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// ssoLogin walks the browser flow by hand and returns the final Location of the
// callback. tamper may change the callback query (state, code) on the way.
func ssoLogin(t *testing.T, e *env, next string, tamper func(url.Values)) string {
	t.Helper()
	c := e.noFollow()
	start := "/api/v1/auth/sso/start"
	if next != "" {
		start += "?next=" + url.QueryEscape(next)
	}
	resp, err := c.Get(e.srv.URL + start)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("start: %d", resp.StatusCode)
	}
	resp, err = c.Get(resp.Header.Get("Location")) // the identity provider approves at once
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	cb, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || cb.Path != "/api/v1/auth/sso/callback" {
		t.Fatalf("authorize answered %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	q := cb.Query()
	if tamper != nil {
		tamper(q)
	}
	resp, err = c.Get(e.srv.URL + cb.Path + "?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("callback: %d", resp.StatusCode)
	}
	return resp.Header.Get("Location")
}

func (e *env) hasSession() bool {
	u, _ := url.Parse(e.srv.URL + "/api/v1/auth/refresh")
	for _, c := range e.client.Jar.Cookies(u) {
		if c.Name == refreshCookie {
			return true
		}
	}
	return false
}

func TestSSOLoginCreatesSession(t *testing.T) {
	idp := oidctest.New("cid", "secret")
	defer idp.Close()
	e := ssoEnv(t, idp, nil)

	_, meta := e.do(t, "GET", "/api/v1/meta", "", nil)
	sso, _ := meta["sso"].(map[string]any)
	if sso["name"] != "Fake" || meta["password_login"] != true {
		t.Fatalf("meta %v", meta)
	}

	if loc := ssoLogin(t, e, "", nil); loc != "/" {
		t.Fatalf("redirect %q", loc)
	}
	if !e.hasSession() {
		t.Fatal("no refresh cookie after SSO")
	}
	resp, body := e.do(t, "POST", "/api/v1/auth/refresh", "", nil, csrfHeader, e.csrf(t))
	if resp.StatusCode != 200 {
		t.Fatalf("refresh: %d %v", resp.StatusCode, body)
	}
	acc := body["account"].(map[string]any)
	if acc["email"] != "ann@example.com" || acc["name"] != "Ann" {
		t.Fatalf("account %v", acc)
	}
	token := body["access_token"].(string)
	if resp, _ := e.do(t, "GET", "/api/v1/me", token, nil); resp.StatusCode != 200 {
		t.Fatalf("me: %d", resp.StatusCode)
	}
	// The same person signing in again lands on the same account.
	if loc := ssoLogin(t, e, "/invite/abc_DEF-1", nil); loc != "/invite/abc_DEF-1" {
		t.Fatalf("next not kept: %q", loc)
	}
	_, orbits := e.do(t, "GET", "/api/v1/orbits", token, nil)
	if len(orbits["data"].([]any)) != 1 {
		t.Fatalf("orbits %v", orbits)
	}
}

func TestSSOIgnoresForeignNext(t *testing.T) {
	idp := oidctest.New("cid", "secret")
	defer idp.Close()
	e := ssoEnv(t, idp, nil)
	if loc := ssoLogin(t, e, "https://evil.example/", nil); loc != "/" {
		t.Fatalf("open redirect: %q", loc)
	}
	if loc := ssoLogin(t, e, "//evil.example", nil); loc != "/" {
		t.Fatalf("open redirect: %q", loc)
	}
}

func TestSSORefusals(t *testing.T) {
	cases := []struct {
		name   string
		want   string
		idp    func(*oidctest.IdP)
		mod    func(*SSOSettings, *Deps)
		tamper func(url.Values)
	}{
		{name: "bad signature", want: "failed", idp: func(i *oidctest.IdP) { i.Wrong = true }},
		{name: "wrong audience", want: "failed", idp: func(i *oidctest.IdP) { i.Edit = func(c map[string]any) { c["aud"] = "other" } }},
		{name: "wrong nonce", want: "failed", idp: func(i *oidctest.IdP) { i.Edit = func(c map[string]any) { c["nonce"] = "other" } }},
		{name: "unverified email", want: "unverified_email", idp: func(i *oidctest.IdP) {
			i.SetUser(oidctest.User{Subject: "s", Email: "ann@example.com", EmailVerified: false})
		}},
		{name: "domain", want: "domain", mod: func(s *SSOSettings, _ *Deps) { s.AllowedDomains = []string{"corp.com"} }},
		{name: "signup closed", want: "signup_closed", mod: func(_ *SSOSettings, d *Deps) { d.AllowSignup = false }},
		{name: "state mismatch", want: "state", tamper: func(q url.Values) { q.Set("state", "forged") }},
		{name: "error from provider", want: "denied", tamper: func(q url.Values) { q.Set("error", "access_denied") }},
		{name: "forged code", want: "failed", tamper: func(q url.Values) { q.Set("code", "nope") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			idp := oidctest.New("cid", "secret")
			defer idp.Close()
			if tc.idp != nil {
				tc.idp(idp)
			}
			e := ssoEnv(t, idp, tc.mod)
			loc := ssoLogin(t, e, "", tc.tamper)
			if loc != "/?sso_error="+tc.want {
				t.Fatalf("got %q, want error %q", loc, tc.want)
			}
			if e.hasSession() {
				t.Fatal("a refused sign-in must not open a session")
			}
		})
	}
}

func TestSSOCallbackWithoutCookie(t *testing.T) {
	idp := oidctest.New("cid", "secret")
	defer idp.Close()
	e := ssoEnv(t, idp, nil)
	resp, err := e.noFollow().Get(e.srv.URL + "/api/v1/auth/sso/callback?code=x&state=y")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("Location") != "/?sso_error=state" {
		t.Fatalf("got %q", resp.Header.Get("Location"))
	}
}

func TestPasswordLoginSwitchedOff(t *testing.T) {
	idp := oidctest.New("cid", "secret")
	defer idp.Close()
	e := ssoEnv(t, idp, func(s *SSOSettings, _ *Deps) { s.PasswordOff = true })
	for _, p := range []string{"/api/v1/auth/login", "/api/v1/auth/register"} {
		resp, body := e.do(t, "POST", p, "", map[string]string{"email": "a@b.co", "password": "correct horse", "name": "A"})
		if resp.StatusCode != 403 || body["error"].(map[string]any)["code"] != "password_login_disabled" {
			t.Fatalf("%s: %d %v", p, resp.StatusCode, body)
		}
	}
	_, meta := e.do(t, "GET", "/api/v1/meta", "", nil)
	if meta["password_login"] != false {
		t.Fatalf("meta %v", meta)
	}
	if loc := ssoLogin(t, e, "", nil); loc != "/" {
		t.Fatalf("SSO must still work: %q", loc)
	}
}

func TestNoSSORoutesWhenOff(t *testing.T) {
	e := newEnv(t)
	resp, _ := e.do(t, "GET", "/api/v1/auth/sso/start", "", nil)
	if resp.StatusCode != 404 {
		t.Fatalf("got %d", resp.StatusCode)
	}
	_, meta := e.do(t, "GET", "/api/v1/meta", "", nil)
	if _, has := meta["sso"]; has || meta["password_login"] != true {
		t.Fatalf("meta %v", meta)
	}
}

func TestAuditAPI(t *testing.T) {
	e := newEnv(t)
	_, reg := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "=HYPERLINK(\"x\")"})
	tok := reg["access_token"].(string)
	_, orbits := e.do(t, "GET", "/api/v1/orbits", tok, nil)
	orbit := orbits["data"].([]any)[0].(map[string]any)["id"].(string)

	for _, em := range []string{"a@x.co", "b@x.co", "c@x.co"} {
		if resp, b := e.do(t, "POST", "/api/v1/orbits/"+orbit+"/invites", tok, map[string]string{"email": em, "role": "viewer"}); resp.StatusCode != 201 {
			t.Fatalf("invite: %d %v", resp.StatusCode, b)
		}
	}
	// A provider that cannot be reached is not audited; a deleted one that does not exist neither.
	e.do(t, "DELETE", "/api/v1/orbits/"+orbit+"/providers/nope", tok, nil)

	_, page := e.do(t, "GET", "/api/v1/orbits/"+orbit+"/audit?limit=2", tok, nil)
	data := page["data"].([]any)
	if len(data) != 2 || page["next"] == "" {
		t.Fatalf("page 1: %v", page)
	}
	first := data[0].(map[string]any)
	if first["action"] != "invite.create" || first["target"] != "c@x.co" || first["actor_email"] != "ann@example.com" {
		t.Fatalf("first %v", first)
	}
	_, page2 := e.do(t, "GET", "/api/v1/orbits/"+orbit+"/audit?limit=50&before="+url.QueryEscape(page["next"].(string)), tok, nil)
	if n := len(page2["data"].([]any)); n != 2 { // invite a + account.register
		t.Fatalf("page 2 has %d: %v", n, page2)
	}
	_, inv := e.do(t, "GET", "/api/v1/orbits/"+orbit+"/audit?action=invite.*", tok, nil)
	if len(inv["data"].([]any)) != 3 {
		t.Fatalf("filter: %v", inv)
	}

	// CSV: formula-leading cells get an apostrophe.
	req, _ := http.NewRequest("GET", e.srv.URL+"/api/v1/orbits/"+orbit+"/audit/export?action=invite.*", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/csv") || !strings.Contains(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("headers %v", resp.Header)
	}
	raw, _ := io.ReadAll(resp.Body)
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(raw), "\xef\xbb\xbf"))).ReadAll()
	if err != nil || len(rows) != 4 {
		t.Fatalf("csv: %v %q", err, raw)
	}
	if rows[1][1] != `'=HYPERLINK("x")` || rows[1][3] != "invite.create" {
		t.Fatalf("row %q", rows[1])
	}

	// An editor is refused.
	_, bob := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "bob@example.com", "password": "correct horse", "name": "Bob"})
	if resp, _ := e.do(t, "GET", "/api/v1/orbits/"+orbit+"/audit", bob["access_token"].(string), nil); resp.StatusCode != 403 {
		t.Fatalf("stranger got %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "GET", "/api/v1/orbits/"+orbit+"/audit/export", bob["access_token"].(string), nil); resp.StatusCode != 403 {
		t.Fatalf("stranger export got %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "GET", "/api/v1/orbits/"+orbit+"/audit", "", nil); resp.StatusCode != 401 {
		t.Fatalf("anonymous got %d", resp.StatusCode)
	}
}

func TestCSVCell(t *testing.T) {
	for in, want := range map[string]string{"": "", "plain": "plain", "=1+1": "'=1+1", "+1": "'+1", "-1": "'-1", "@a": "'@a", "\tx": "'\tx", "a=b": "a=b"} {
		if got := csvCell(in); got != want {
			t.Errorf("csvCell(%q) = %q, want %q", in, got, want)
		}
	}
}
