package httpapi

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"mercury/internal/oidc/oidctest"
)

func (e *env) forgot(t *testing.T, email string) (*http.Response, map[string]any) {
	t.Helper()
	return e.do(t, "POST", "/api/v1/auth/password/forgot", "", map[string]string{"email": email})
}

func tokenOf(t *testing.T, link string) string {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil || u.Path != "/reset" || u.Query().Get("token") == "" {
		t.Fatalf("not a reset link: %q", link)
	}
	return u.Query().Get("token")
}

func (e *env) reset(t *testing.T, token, password string) (*http.Response, map[string]any) {
	t.Helper()
	return e.do(t, "POST", "/api/v1/auth/password/reset", "", map[string]string{"token": token, "password": password})
}

func TestMetaOffersResetOnlyWithMail(t *testing.T) {
	plain := newEnv(t)
	if _, m := plain.do(t, "GET", "/api/v1/meta", "", nil); m["password_reset"] != false {
		t.Fatalf("without SMTP: %v", m["password_reset"])
	}
	withSMTP := newEnv(t, withMail(newMailSink(t)))
	if _, m := withSMTP.do(t, "GET", "/api/v1/meta", "", nil); m["password_reset"] != true {
		t.Fatalf("with SMTP: %v", m["password_reset"])
	}
	sink := newMailSink(t)
	idp := oidctest.New("cid", "secret")
	defer idp.Close()
	ssoOnly := ssoEnv(t, idp, func(s *SSOSettings, d *Deps) { s.PasswordOff = true; withMail(sink)(d) })
	if _, m := ssoOnly.do(t, "GET", "/api/v1/meta", "", nil); m["password_reset"] != false {
		t.Fatalf("password sign-in off: %v", m["password_reset"])
	}
	resp, body := ssoOnly.forgot(t, "ann@example.com")
	wantCode(t, resp, body, http.StatusForbidden, "password_login_disabled")
}

func TestForgotWithoutMailServer(t *testing.T) {
	e := newEnv(t)
	registerAs(t, e, "ann@example.com", "Ann")
	resp, body := e.forgot(t, "ann@example.com")
	wantCode(t, resp, body, http.StatusConflict, "email_not_configured")
}

func TestForgotAnswersTheSameAndMailsOnlyKnownAccounts(t *testing.T) {
	sink := newMailSink(t)
	e := newEnv(t, withMail(sink))
	registerAs(t, e, "ann@example.com", "Ann")

	r1, b1 := e.forgot(t, "ann@example.com")
	r2, b2 := e.forgot(t, "nobody@example.com")
	r3, b3 := e.forgot(t, "not an address")
	r4, b4 := e.forgot(t, "")
	for i, r := range []*http.Response{r1, r2, r3, r4} {
		if r.StatusCode != http.StatusAccepted {
			t.Fatalf("answer %d: status %d", i, r.StatusCode)
		}
	}
	for i, b := range []map[string]any{b2, b3, b4} {
		if !reflect.DeepEqual(b1, b) {
			t.Fatalf("answer %d differs: %v vs %v", i+1, b, b1)
		}
	}
	e.s.mailWG.Wait()
	got := sink.all()
	if len(got) != 1 || got[0].To != "ann@example.com" {
		t.Fatalf("emails: %+v", got)
	}
	m := got[0]
	if !strings.Contains(m.Head.Get("Subject"), "=?utf-8?") && !strings.Contains(m.Head.Get("Subject"), "password") {
		t.Fatalf("subject %q", m.Head.Get("Subject"))
	}
	l := m.link(t)
	if !strings.HasPrefix(l, "http://localhost/reset?token=") {
		t.Fatalf("link %q is not built from the public URL", l)
	}
	if len(tokenOf(t, l)) < 43 { // 32 bytes in base64url
		t.Fatalf("token too short: %q", l)
	}
	if !strings.Contains(m.HTML, `href="`+l+`"`) || strings.Contains(strings.ToLower(m.HTML), "<img") {
		t.Fatalf("html part: %s", m.HTML)
	}
	if !strings.Contains(m.Text, "Мы") && !strings.Contains(m.Text, "пароль") {
		t.Fatalf("expected the Russian text for a ru account: %q", m.Text)
	}
}

func TestForgotDisabledAccountGetsNoMail(t *testing.T) {
	sink := newMailSink(t)
	e := newEnv(t, withMail(sink))
	registerAs(t, e, "ann@example.com", "Ann")
	if _, err := e.db.W.Exec(`UPDATE accounts SET status = 'disabled' WHERE email = 'ann@example.com'`); err != nil {
		t.Fatal(err)
	}
	resp, _ := e.forgot(t, "ann@example.com")
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status %d", resp.StatusCode)
	}
	e.s.mailWG.Wait()
	if sink.count() != 0 {
		t.Fatal("a disabled account got an email")
	}
}

func TestResetFlowRevokesSessionsAndLinkIsSingleUse(t *testing.T) {
	sink := newMailSink(t)
	e := newEnv(t, withMail(sink))
	oldAccess, _ := registerAs(t, e, "ann@example.com", "Ann")
	// A second browser, signed in too.
	jar, _ := cookiejar.New(nil)
	other := &env{srv: e.srv, client: &http.Client{Jar: jar}, bus: e.bus}
	_, lb := other.do(t, "POST", "/api/v1/auth/login", "", map[string]string{"email": "ann@example.com", "password": "correct horse"})
	otherAccess := lb["access_token"].(string)

	e.forgot(t, "ann@example.com")
	e.s.mailWG.Wait()
	token := tokenOf(t, sink.wait(1)[0].link(t))

	if resp, body := e.do(t, "POST", "/api/v1/auth/password/reset/check", "", map[string]string{"token": token}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("check: %d %v", resp.StatusCode, body)
	}
	// The registration rule: at least 8 characters. A refused password does not spend the link.
	resp, body := e.reset(t, token, "short")
	wantCode(t, resp, body, http.StatusUnprocessableEntity, "validation")
	if body["error"].(map[string]any)["field"] != "new_password" {
		t.Fatalf("field: %v", body)
	}
	if resp, body := e.reset(t, token, "brand new horse"); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("reset: %d %v", resp.StatusCode, body)
	}

	// Every session is gone, at once: the access tokens and the refresh cookies.
	for name, tok := range map[string]string{"first": oldAccess, "second": otherAccess} {
		resp, body := e.do(t, "GET", "/api/v1/me", tok, nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s session still works: %d %v", name, resp.StatusCode, body)
		}
	}
	if resp, _ := other.do(t, "POST", "/api/v1/auth/refresh", "", nil, csrfHeader, other.csrf(t)); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("refresh after reset: %d", resp.StatusCode)
	}
	// The old password is dead, the new one works.
	if resp, _ := e.do(t, "POST", "/api/v1/auth/login", "", map[string]string{"email": "ann@example.com", "password": "correct horse"}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old password: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", "/api/v1/auth/login", "", map[string]string{"email": "ann@example.com", "password": "brand new horse"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("new password: %d", resp.StatusCode)
	}

	// Single use.
	resp, body = e.reset(t, token, "another horse here")
	wantCode(t, resp, body, http.StatusGone, "reset_invalid")
	resp, body = e.do(t, "POST", "/api/v1/auth/password/reset/check", "", map[string]string{"token": token})
	wantCode(t, resp, body, http.StatusGone, "reset_invalid")
	// And the audit trail knows.
	var n int
	e.db.R.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action IN ('account.password.reset', 'account.password.reset_request')`).Scan(&n)
	if n != 2 {
		t.Fatalf("audit entries: %d", n)
	}
}

func TestResetLinkExpires(t *testing.T) {
	sink := newMailSink(t)
	e := newEnv(t, withMail(sink))
	registerAs(t, e, "ann@example.com", "Ann")
	e.forgot(t, "ann@example.com")
	token := tokenOf(t, sink.wait(1)[0].link(t))
	var exp, created int64
	e.db.R.QueryRow(`SELECT expires_at, created_at FROM password_resets`).Scan(&exp, &created)
	if d := exp - created; d != 30*60*1000 {
		t.Fatalf("lifetime %d ms, want 30 minutes", d)
	}
	if _, err := e.db.W.Exec(`UPDATE password_resets SET expires_at = ?`, created-1); err != nil {
		t.Fatal(err)
	}
	resp, body := e.reset(t, token, "brand new horse")
	wantCode(t, resp, body, http.StatusGone, "reset_invalid")
	resp, body = e.do(t, "POST", "/api/v1/auth/password/reset/check", "", map[string]string{"token": token})
	wantCode(t, resp, body, http.StatusGone, "reset_invalid")
}

func TestNewRequestEndsTheOlderLinks(t *testing.T) {
	sink := newMailSink(t)
	e := newEnv(t, withMail(sink))
	registerAs(t, e, "ann@example.com", "Ann")
	e.forgot(t, "ann@example.com")
	e.s.mailWG.Wait()
	first := tokenOf(t, sink.wait(1)[0].link(t))
	e.forgot(t, "ann@example.com")
	e.s.mailWG.Wait()
	second := tokenOf(t, sink.wait(2)[1].link(t))
	if first == second {
		t.Fatal("the same token twice")
	}
	resp, body := e.reset(t, first, "brand new horse")
	wantCode(t, resp, body, http.StatusGone, "reset_invalid")
	if resp, body := e.reset(t, second, "brand new horse"); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("newer link: %d %v", resp.StatusCode, body)
	}
}

func TestResetUnknownOrEmptyToken(t *testing.T) {
	e := newEnv(t, withMail(newMailSink(t)))
	for _, tok := range []string{"", "nope", strings.Repeat("a", 43)} {
		resp, body := e.reset(t, tok, "brand new horse")
		wantCode(t, resp, body, http.StatusGone, "reset_invalid")
	}
}

func TestTokenIsStoredOnlyAsHash(t *testing.T) {
	sink := newMailSink(t)
	e := newEnv(t, withMail(sink))
	registerAs(t, e, "ann@example.com", "Ann")
	e.forgot(t, "ann@example.com")
	token := tokenOf(t, sink.wait(1)[0].link(t))
	var raw []byte
	if err := e.db.R.QueryRow(`SELECT token_hash FROM password_resets`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if len(raw) != 32 || strings.Contains(string(raw), token) {
		t.Fatalf("stored %d bytes, not a SHA-256", len(raw))
	}
}

func TestForgotRateLimits(t *testing.T) {
	sink := newMailSink(t)
	// Per email: three requests for one address, the fourth is refused, even
	// for an address that has no account (so the limit tells nothing).
	e := newEnv(t, withMail(sink))
	e.s.resetIPLimit = newRateLimiter(1000, time.Hour, 1000)
	registerAs(t, e, "ann@example.com", "Ann")
	for _, email := range []string{"ann@example.com", "ghost@example.com"} {
		for i := 0; i < 3; i++ {
			if resp, _ := e.forgot(t, email); resp.StatusCode != http.StatusAccepted {
				t.Fatalf("%s request %d: %d", email, i, resp.StatusCode)
			}
		}
	}
	for _, email := range []string{"ann@example.com", "ghost@example.com"} {
		resp, body := e.forgot(t, email)
		wantCode(t, resp, body, http.StatusTooManyRequests, "rate_limited")
		if resp.Header.Get("Retry-After") == "" {
			t.Fatal("no Retry-After")
		}
	}
	// A different spelling of the same address shares the budget.
	if resp, _ := e.forgot(t, " ANN@example.com "); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("case variant: %d", resp.StatusCode)
	}

	// Per IP: different addresses from one IP run out after a burst of five.
	e2 := newEnv(t, withMail(newMailSink(t)))
	limited := 0
	for i := 0; i < 8; i++ {
		resp, _ := e2.forgot(t, "user"+string(rune('a'+i))+"@example.com")
		if resp.StatusCode == http.StatusTooManyRequests {
			limited++
		}
	}
	if limited != 3 {
		t.Fatalf("%d of 8 requests were refused, want 3", limited)
	}
}

func TestResetEndpointIsRateLimitedPerIP(t *testing.T) {
	e := newEnv(t, withMail(newMailSink(t)))
	seen := false
	for i := 0; i < 20; i++ {
		resp, _ := e.reset(t, "nope", "brand new horse")
		if resp.StatusCode == http.StatusTooManyRequests {
			seen = true
		}
	}
	if !seen {
		t.Fatal("guessing tokens is not limited")
	}
}

func TestResetForSSOAccountSetsFirstPassword(t *testing.T) {
	sink := newMailSink(t)
	idp := oidctest.New("cid", "secret")
	defer idp.Close()
	e := ssoEnv(t, idp, func(_ *SSOSettings, d *Deps) { withMail(sink)(d) })
	ssoLogin(t, e, "", nil) // creates ann@example.com with no password
	_, body := e.do(t, "POST", "/api/v1/auth/refresh", "", nil, csrfHeader, e.csrf(t))
	access := body["access_token"].(string)
	if _, me := e.do(t, "GET", "/api/v1/me", access, nil); me["has_password"] != false {
		t.Fatalf("expected no password: %v", me)
	}

	// Password sign-in is on, so the same rule as "set a first password" in the
	// account page applies: the link is sent and reset sets one.
	e.forgot(t, "ann@example.com")
	mail := sink.wait(1)[0]
	if !strings.Contains(mail.Text, "SSO") {
		t.Fatalf("the email should explain the account signs in with SSO: %q", mail.Text)
	}
	if resp, body := e.reset(t, tokenOf(t, mail.link(t)), "first password ever"); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("reset: %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, "POST", "/api/v1/auth/login", "", map[string]string{"email": "ann@example.com", "password": "first password ever"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("sign-in with the new password: %d", resp.StatusCode)
	}
	var action string
	e.db.R.QueryRow(`SELECT action FROM audit_log WHERE action LIKE 'account.password.%' AND action <> 'account.password.reset_request'`).Scan(&action)
	if action != "account.password.set" {
		t.Fatalf("audit action %q", action)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestTokensNeverReachTheLog(t *testing.T) {
	sink := newMailSink(t)
	var logs syncBuf
	e := newEnv(t, withMail(sink), func(d *Deps) {
		d.Log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	tok, _ := registerAs(t, e, "ann@example.com", "Ann")
	orbit := firstOrbit(t, e, tok)

	_, inv := e.do(t, "POST", "/api/v1/orbits/"+orbit+"/invites", tok, map[string]string{"email": "bob@example.com", "role": "editor"})
	url, _ := inv["url"].(string)
	if url == "" {
		t.Fatalf("invite: %v", inv)
	}
	inviteToken := url[strings.LastIndex(url, "/")+1:]

	e.forgot(t, "ann@example.com")
	e.s.mailWG.Wait()
	resetToken := tokenOf(t, sink.wait(2)[1].link(t)) // the invite came first
	e.do(t, "POST", "/api/v1/auth/password/reset/check", "", map[string]string{"token": resetToken})
	// The mail server refuses the next one: the failure is logged, the link must not be.
	sink.mu.Lock()
	sink.fail = true
	sink.mu.Unlock()
	e.reset(t, resetToken, "brand new horse")
	e.forgot(t, "ann@example.com")
	e.s.mailWG.Wait()

	out := logs.String()
	if !strings.Contains(out, "password reset: email not sent") {
		t.Fatalf("expected the failed send in the log:\n%s", out)
	}
	for name, secret := range map[string]string{"reset token": resetToken, "invite token": inviteToken} {
		if strings.Contains(out, secret) {
			t.Fatalf("the %s is in the log:\n%s", name, out)
		}
	}
}
