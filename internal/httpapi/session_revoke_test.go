package httpapi

import (
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"mercury/internal/egress"
	"mercury/internal/events"
	"mercury/internal/identity"
	"mercury/internal/metrics"
	"mercury/internal/secrets"
	"mercury/internal/store"
	"mercury/internal/studio"
)

func wantCode(t *testing.T, resp *http.Response, body map[string]any, status int, code string) {
	t.Helper()
	if resp.StatusCode != status {
		t.Fatalf("status %d (%v), want %d", resp.StatusCode, body, status)
	}
	if code != "" {
		if got := body["error"].(map[string]any)["code"]; got != code {
			t.Fatalf("code %v, want %s", got, code)
		}
	}
}

func TestLogoutKillsTheAccessTokenAtOnce(t *testing.T) {
	e := newEnv(t)
	a, _ := registerAs(t, e, "ann@example.com", "Ann")
	if resp, _ := e.do(t, "GET", "/api/v1/me", a, nil); resp.StatusCode != 200 {
		t.Fatalf("me before: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", "/api/v1/auth/logout", "", map[string]string{}, csrfHeader, e.csrf(t)); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("logout: %d", resp.StatusCode)
	}
	resp, body := e.do(t, "GET", "/api/v1/me", a, nil)
	wantCode(t, resp, body, http.StatusUnauthorized, "session_revoked")
}

func TestRevokingAnotherSessionKillsOnlyThatToken(t *testing.T) {
	e := newEnv(t)
	a, _ := registerAs(t, e, "ann@example.com", "Ann")
	jar, _ := cookiejar.New(nil)
	o := &env{srv: e.srv, client: &http.Client{Jar: jar}, bus: e.bus}
	_, b := o.do(t, "POST", "/api/v1/auth/login", "", map[string]string{"email": "ann@example.com", "password": "correct horse"})
	other := b["access_token"].(string)

	_, list := e.do(t, "GET", "/api/v1/me/sessions", a, nil)
	var theirs string
	for _, s := range list["data"].([]any) {
		if s := s.(map[string]any); s["current"] != true {
			theirs = s["id"].(string)
		}
	}
	if resp, _ := e.do(t, "DELETE", "/api/v1/me/sessions/"+theirs, a, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke: %d", resp.StatusCode)
	}
	resp, body := e.do(t, "GET", "/api/v1/me", other, nil)
	wantCode(t, resp, body, http.StatusUnauthorized, "session_revoked")
	if resp, _ := e.do(t, "GET", "/api/v1/me", a, nil); resp.StatusCode != 200 {
		t.Fatalf("the caller's own token must live: %d", resp.StatusCode)
	}
}

func TestPasswordChangeKillsOtherSessionsAccessTokens(t *testing.T) {
	e := newEnv(t)
	a, _ := registerAs(t, e, "ann@example.com", "Ann")
	jar, _ := cookiejar.New(nil)
	o := &env{srv: e.srv, client: &http.Client{Jar: jar}, bus: e.bus}
	_, b := o.do(t, "POST", "/api/v1/auth/login", "", map[string]string{"email": "ann@example.com", "password": "correct horse"})
	other := b["access_token"].(string)
	if resp, _ := e.do(t, "GET", "/api/v1/me", other, nil); resp.StatusCode != 200 {
		t.Fatalf("other before: %d", resp.StatusCode)
	}
	if resp, body := e.do(t, "POST", "/api/v1/me/password", a, map[string]string{"current_password": "correct horse", "new_password": "fresh password"}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("change: %d %v", resp.StatusCode, body)
	}
	resp, body := e.do(t, "GET", "/api/v1/me", other, nil)
	wantCode(t, resp, body, http.StatusUnauthorized, "session_revoked")
	if resp, _ := e.do(t, "GET", "/api/v1/me", a, nil); resp.StatusCode != 200 {
		t.Fatalf("own token after change: %d", resp.StatusCode)
	}
}

func TestRevokeOthersKillsTheirAccessTokens(t *testing.T) {
	e := newEnv(t)
	a, _ := registerAs(t, e, "ann@example.com", "Ann")
	jar, _ := cookiejar.New(nil)
	o := &env{srv: e.srv, client: &http.Client{Jar: jar}, bus: e.bus}
	_, b := o.do(t, "POST", "/api/v1/auth/login", "", map[string]string{"email": "ann@example.com", "password": "correct horse"})
	other := b["access_token"].(string)
	if resp, _ := e.do(t, "DELETE", "/api/v1/me/sessions", a, nil); resp.StatusCode != 200 {
		t.Fatalf("revoke others: %d", resp.StatusCode)
	}
	resp, body := e.do(t, "GET", "/api/v1/me", other, nil)
	wantCode(t, resp, body, http.StatusUnauthorized, "session_revoked")
}

func TestDisabledAccountTokensAreRefused(t *testing.T) {
	e := newEnv(t)
	a, id := registerAs(t, e, "ann@example.com", "Ann")
	if resp, _ := e.do(t, "GET", "/api/v1/me", a, nil); resp.StatusCode != 200 {
		t.Fatalf("before: %d", resp.StatusCode)
	}
	// Another process disables the account: the 3 s cache must lapse first.
	if _, err := e.db.W.Exec(`UPDATE accounts SET status = 'disabled' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(identity.DefaultSessionCacheTTL + 2*time.Second)
	for {
		resp, body := e.do(t, "GET", "/api/v1/me", a, nil)
		if resp.StatusCode == http.StatusUnauthorized {
			wantCode(t, resp, body, http.StatusUnauthorized, "account_disabled")
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("disabled account still served")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// Two servers on one database, as MERCURY_MODE=api replicas are: a logout on
// one is seen by the other once its short cache lapses.
func TestRevocationReachesAnotherProcess(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	rand.Read(key)
	kr, _ := secrets.NewKeyring(key)
	mk := func() (*env, *identity.Service) {
		ids, err := identity.NewService(db, kr, identity.NewPasswordHasher(2), nil)
		if err != nil {
			t.Fatal(err)
		}
		ids.SetSessionCacheTTL(100 * time.Millisecond)
		bus := events.NewBus(64)
		srv := httptest.NewServer(New(Deps{
			Log: slog.New(slog.NewTextHandler(io.Discard, nil)), DB: db, Identity: ids, Bus: bus,
			Studio: studio.New(db, kr, ids, egress.NewClient(egress.Options{AllowPrivate: true}), nil), Metrics: metrics.New(),
			SPA: http.NotFoundHandler(), Version: "test", PublicURL: "http://localhost", AllowSignup: true,
		}))
		t.Cleanup(srv.Close)
		jar, _ := cookiejar.New(nil)
		return &env{srv: srv, client: &http.Client{Jar: jar}, bus: bus, db: db}, ids
	}
	one, _ := mk()
	two, _ := mk()

	a, _ := registerAs(t, one, "ann@example.com", "Ann")
	// Warm the second process's cache with a "live" answer.
	if resp, _ := two.do(t, "GET", "/api/v1/me", a, nil); resp.StatusCode != 200 {
		t.Fatalf("second process before: %d", resp.StatusCode)
	}
	if resp, _ := one.do(t, "POST", "/api/v1/auth/logout", "", map[string]string{}, csrfHeader, one.csrf(t)); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("logout: %d", resp.StatusCode)
	}
	// The first process knows at once.
	resp, body := one.do(t, "GET", "/api/v1/me", a, nil)
	wantCode(t, resp, body, http.StatusUnauthorized, "session_revoked")
	// The second one within the cache lifetime.
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, body := two.do(t, "GET", "/api/v1/me", a, nil)
		if resp.StatusCode == http.StatusUnauthorized {
			wantCode(t, resp, body, http.StatusUnauthorized, "session_revoked")
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the other process never saw the revocation")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
