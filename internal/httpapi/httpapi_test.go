package httpapi

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mercury/internal/egress"
	"mercury/internal/events"
	"mercury/internal/identity"
	"mercury/internal/metrics"
	"mercury/internal/secrets"
	"mercury/internal/store"
	"mercury/internal/store/storetest"
	"mercury/internal/studio"
)

// testKeyring is the key ring of the env being built (tests are not parallel).
var testKeyring *secrets.Keyring

type env struct {
	srv    *httptest.Server
	client *http.Client
	bus    *events.Bus
	db     *store.DB
	s      *Server
}

func newEnv(t *testing.T, opts ...func(*Deps)) *env {
	t.Helper()
	ctx := context.Background()
	db, err := storetest.Open(ctx, t, "api.db")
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
	testKeyring = kr
	ids, err := identity.NewService(db, kr, identity.NewPasswordHasher(2), nil)
	if err != nil {
		t.Fatal(err)
	}
	bus := events.NewBus(64)
	d := Deps{
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), DB: db, Identity: ids, Bus: bus,
		Studio: studio.New(db, kr, ids, egress.NewClient(egress.Options{AllowPrivate: true}), nil), Metrics: metrics.New(),
		SPA: http.NotFoundHandler(), Version: "test", PublicURL: "http://localhost", AllowSignup: true,
	}
	for _, o := range opts {
		o(&d)
	}
	s, h := build(d)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	return &env{srv: srv, client: &http.Client{Jar: jar}, bus: bus, db: db, s: s}
}

func (e *env) do(t *testing.T, method, path, token string, body any, headers ...string) (*http.Response, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func (e *env) csrf(t *testing.T) string {
	t.Helper()
	req, _ := http.NewRequest("GET", e.srv.URL+"/", nil)
	for _, c := range e.client.Jar.Cookies(req.URL) {
		if c.Name == csrfCookie {
			return c.Value
		}
	}
	t.Fatal("no csrf cookie")
	return ""
}

func TestAuthFlow(t *testing.T) {
	e := newEnv(t)
	resp, body := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register: %d %v", resp.StatusCode, body)
	}
	token := body["access_token"].(string)

	resp, body = e.do(t, "GET", "/api/v1/me", token, nil)
	if resp.StatusCode != 200 || body["email"] != "ann@example.com" {
		t.Fatalf("me: %d %v", resp.StatusCode, body)
	}
	if _, ok := body["password_hash"]; ok {
		t.Fatal("password hash leaked")
	}

	// Refresh needs the CSRF header.
	resp, _ = e.do(t, "POST", "/api/v1/auth/refresh", "", map[string]string{})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("refresh without csrf: %d", resp.StatusCode)
	}
	resp, body = e.do(t, "POST", "/api/v1/auth/refresh", "", map[string]string{}, csrfHeader, e.csrf(t))
	if resp.StatusCode != 200 || body["access_token"] == "" {
		t.Fatalf("refresh: %d %v", resp.StatusCode, body)
	}

	resp, _ = e.do(t, "POST", "/api/v1/auth/logout", "", map[string]string{}, csrfHeader, e.csrf(t))
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("logout: %d", resp.StatusCode)
	}
	resp, _ = e.do(t, "POST", "/api/v1/auth/refresh", "", map[string]string{}, csrfHeader, "x")
	if resp.StatusCode == 200 {
		t.Fatal("refresh after logout must fail")
	}
}

func TestErrorsAndGuards(t *testing.T) {
	e := newEnv(t)
	resp, body := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "bad", "password": "correct horse", "name": "A"})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("validation: %d %v", resp.StatusCode, body)
	}
	resp, _ = e.do(t, "POST", "/api/v1/auth/login", "", map[string]string{"email": "x@y.z", "password": "nope", "extra": "1"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", resp.StatusCode)
	}
	resp, _ = e.do(t, "GET", "/api/v1/me", "garbage", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad token: %d", resp.StatusCode)
	}
	resp, _ = e.do(t, "POST", "/api/v1/auth/login", "", map[string]string{"email": "a@b.co", "password": "x"}, "Origin", "https://evil.example")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin: %d", resp.StatusCode)
	}
	req, _ := http.NewRequest("POST", e.srv.URL+"/api/v1/auth/login", strings.NewReader("email=a"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r2, _ := e.client.Do(req)
	if r2.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("form post: %d", r2.StatusCode)
	}
	resp, _ = e.do(t, "GET", "/api/v1/nope", "", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown endpoint: %d", resp.StatusCode)
	}
}

func TestLoginRateLimit(t *testing.T) {
	e := newEnv(t)
	limited := false
	for i := 0; i < 12; i++ {
		resp, _ := e.do(t, "POST", "/api/v1/auth/login", "", map[string]string{"email": "a@b.co", "password": "wrong pass"})
		if resp.StatusCode == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("login must be rate limited")
	}
}

// Every page load refreshes the session; a burst of reloads (or a login limit
// already spent) must not turn into 429 and a sign-out.
func TestRefreshHasItsOwnLimit(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 12; i++ {
		e.do(t, "POST", "/api/v1/auth/login", "", map[string]string{"email": "a@b.co", "password": "wrong pass"})
	}
	for i := 0; i < 30; i++ {
		resp, _ := e.do(t, "POST", "/api/v1/auth/refresh", "", map[string]string{})
		if resp.StatusCode == http.StatusTooManyRequests {
			t.Fatalf("refresh #%d was rate limited", i)
		}
	}
}

func TestOrbitsAndIsolation(t *testing.T) {
	e := newEnv(t)
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	_, b := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "bob@example.com", "password": "correct horse", "name": "Bob"})
	ann, bob := a["access_token"].(string), b["access_token"].(string)

	resp, o := e.do(t, "POST", "/api/v1/orbits", ann, map[string]string{"name": "Research"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create orbit: %d %v", resp.StatusCode, o)
	}
	id := o["id"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", ann, nil)
	if n := len(list["data"].([]any)); n != 2 {
		t.Fatalf("ann should have 2 orbits, got %d", n)
	}
	for _, p := range []string{"/api/v1/orbits/" + id, "/api/v1/orbits/" + id + "/members", "/api/v1/orbits/" + id + "/events"} {
		resp, _ := e.do(t, "GET", p, bob, nil)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("bob %s: %d", p, resp.StatusCode)
		}
	}
}

func TestSSEStreamAndResume(t *testing.T) {
	e := newEnv(t)
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	token := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", token, nil)
	orbitID := list["data"].([]any)[0].(map[string]any)["id"].(string)
	topic := "orbit:" + orbitID

	missed := e.bus.Publish(topic, "before", map[string]int{"n": 0})
	e.bus.Publish(topic, "missed", map[string]int{"n": 1})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", e.srv.URL+"/api/v1/orbits/"+orbitID+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Last-Event-ID", itoa(missed.ID))
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %s", ct)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		e.bus.Publish(topic, "live", map[string]int{"n": 2})
	}()
	sc := bufio.NewScanner(resp.Body)
	var got []string
	for sc.Scan() && len(got) < 2 {
		if ev, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
			got = append(got, ev)
		}
	}
	if strings.Join(got, ",") != "missed,live" {
		t.Fatalf("events %v", got)
	}
}

func itoa(n uint64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestInviteFlowOverHTTP(t *testing.T) {
	e := newEnv(t)
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	ann := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", ann, nil)
	orbitID := list["data"].([]any)[0].(map[string]any)["id"].(string)

	resp, body := e.do(t, "POST", "/api/v1/orbits/"+orbitID+"/invites", ann, map[string]string{"email": "bob@example.com", "role": "editor"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("invite: %d %v", resp.StatusCode, body)
	}
	url := body["url"].(string)
	token := url[strings.LastIndex(url, "/")+1:]

	resp, body = e.do(t, "GET", "/api/v1/invites/"+token, "", nil)
	if resp.StatusCode != 200 || body["orbit_name"] != "Ann" {
		t.Fatalf("preview: %d %v", resp.StatusCode, body)
	}

	_, b := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "bob@example.com", "password": "correct horse", "name": "Bob"})
	bob := b["access_token"].(string)
	resp, body = e.do(t, "POST", "/api/v1/invites/"+token+"/accept", bob, nil)
	if resp.StatusCode != 200 || body["role"] != "editor" {
		t.Fatalf("accept: %d %v", resp.StatusCode, body)
	}
	bobID := b["account"].(map[string]any)["id"].(string)

	// Body-less DELETE is allowed; the Bearer token is the CSRF protection.
	resp, _ = e.do(t, "DELETE", "/api/v1/orbits/"+orbitID+"/members/"+bobID, bob, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("bob leaving: %d", resp.StatusCode)
	}
	resp, _ = e.do(t, "GET", "/api/v1/orbits/"+orbitID, bob, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bob after leaving: %d", resp.StatusCode)
	}
}

func TestValidationReasonAndRedaction(t *testing.T) {
	e := newEnv(t)
	_, body := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "a@b.co", "password": "short", "name": "A"})
	er := body["error"].(map[string]any)
	if er["field"] != "password" || er["reason"] != "too_short" {
		t.Fatalf("validation error %v", er)
	}
	if got := redactPath("/api/v1/invites/SECRET/accept"); got != "/api/v1/invites/[redacted]/accept" {
		t.Fatalf("redact: %s", got)
	}
	if got := redactPath("/invite/SECRET"); got != "/invite/[redacted]" {
		t.Fatalf("redact: %s", got)
	}
}

func TestRedactPathCoversEveryTokenRoute(t *testing.T) {
	for in, want := range map[string]string{
		"/api/v1/public/AbC123/chat":      "/api/v1/public/[redacted]/chat",
		"/api/v1/public/AbC123":           "/api/v1/public/[redacted]",
		"/api/v1/public/waits/tok/answer": "/api/v1/public/waits/[redacted]/answer",
		"/c/AbC123":                       "/c/[redacted]",
		"/api/v1/hooks/tok":               "/api/v1/hooks/[redacted]",
		"/api/v1/invites/tok/accept":      "/api/v1/invites/[redacted]/accept",
		"/api/v1/orbits/o1/flows":         "/api/v1/orbits/o1/flows",
	} {
		if got := redactPath(in); got != want {
			t.Errorf("redactPath(%q) = %q, want %q", in, got, want)
		}
	}
}
