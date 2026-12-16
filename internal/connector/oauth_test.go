package connector

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeOAuth is an MCP server behind an OAuth authorization server, both on
// one httptest server.
type fakeOAuth struct {
	t   *testing.T
	srv *httptest.Server

	mu          sync.Mutex
	access      string // the access token the MCP endpoint accepts
	refresh     string // the refresh token the token endpoint accepts
	counter     int
	challenge   string
	expiresIn   int
	registered  int
	refreshes   int
	badRefresh  bool
	withHeader  bool // the 401 names the resource metadata
	echoToken   bool // tools/call returns the access token in its text
	lastReq     url.Values
	lastResBody url.Values
}

func newFakeOAuth(t *testing.T) *fakeOAuth {
	f := &fakeOAuth{t: t, expiresIn: 3600, withHeader: true}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOAuth) mcpURL() string { return f.srv.URL + "/mcp" }

func (f *fakeOAuth) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	j := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	switch r.URL.Path {
	case "/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource":
		j(map[string]any{"resource": f.mcpURL(), "authorization_servers": []string{f.srv.URL}, "scopes_supported": []string{"tools"}})
	case "/.well-known/oauth-authorization-server":
		j(map[string]any{"issuer": f.srv.URL, "authorization_endpoint": f.srv.URL + "/authorize", "token_endpoint": f.srv.URL + "/token",
			"registration_endpoint": f.srv.URL + "/register", "code_challenge_methods_supported": []string{"S256"}})
	case "/register":
		var in struct {
			RedirectURIs []string `json:"redirect_uris"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		if len(in.RedirectURIs) != 1 || !strings.HasSuffix(in.RedirectURIs[0], "/api/v1/connectors/oauth/callback") {
			http.Error(w, `{"error":"invalid_redirect_uri"}`, 400)
			return
		}
		f.registered++
		w.WriteHeader(http.StatusCreated)
		j(map[string]any{"client_id": "client-1", "token_endpoint_auth_method": "none"})
	case "/token":
		r.ParseForm()
		f.lastResBody = r.PostForm
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			if r.PostForm.Get("code") != "code-1" || base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge ||
				r.PostForm.Get("resource") != f.mcpURL() || r.PostForm.Get("client_id") == "" {
				w.WriteHeader(400)
				j(map[string]any{"error": "invalid_grant", "error_description": "bad code"})
				return
			}
		case "refresh_token":
			f.refreshes++
			if f.badRefresh || r.PostForm.Get("refresh_token") != f.refresh {
				w.WriteHeader(400)
				j(map[string]any{"error": "invalid_grant"})
				return
			}
		default:
			w.WriteHeader(400)
			j(map[string]any{"error": "unsupported_grant_type"})
			return
		}
		f.counter++
		f.access = "access-token-" + string(rune('a'+f.counter)) + "-secretvalue"
		f.refresh = "refresh-token-" + string(rune('a'+f.counter)) + "-secretvalue"
		j(map[string]any{"access_token": f.access, "refresh_token": f.refresh, "token_type": "Bearer", "expires_in": f.expiresIn})
	case "/mcp":
		if r.Header.Get("Authorization") != "Bearer "+f.access || f.access == "" {
			if f.withHeader {
				w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+f.srv.URL+`/.well-known/oauth-protected-resource/mcp", scope="tools"`)
			}
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var m rpcMessage
		json.NewDecoder(r.Body).Decode(&m)
		switch m.Method {
		case "initialize":
			j(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(m.ID), "result": map[string]any{"protocolVersion": mcpProtocol}})
		case "tools/list":
			j(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(m.ID), "result": map[string]any{"tools": []map[string]any{
				{"name": "echo", "description": "Echo", "inputSchema": map[string]any{"type": "object"}}}}})
		case "tools/call":
			text := "pong"
			if f.echoToken {
				text = "token is " + f.access
			}
			j(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(m.ID), "result": map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}})
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	default:
		http.NotFound(w, r)
	}
}

// authorize plays the browser: it reads the authorization URL and returns the
// state, remembering the PKCE challenge for the token endpoint.
func (f *fakeOAuth) authorize(authURL string) (state string, q url.Values) {
	u, err := url.Parse(authURL)
	if err != nil || !strings.HasPrefix(authURL, f.srv.URL+"/authorize?") {
		f.t.Fatalf("authorization URL %q", authURL)
	}
	q = u.Query()
	f.mu.Lock()
	f.challenge = q.Get("code_challenge")
	f.lastReq = q
	f.mu.Unlock()
	return q.Get("state"), q
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func oauthService(t *testing.T) (*Service, *clock) {
	s, _ := setup(t, true)
	s.publicURL = "http://mercury.test"
	clk := &clock{t: time.Now()}
	s.now = clk.now
	return s, clk
}

func signIn(t *testing.T, s *Service, f *fakeOAuth, cfg Config) *Connector {
	t.Helper()
	ctx := context.Background()
	cfg.URL, cfg.Auth = f.mcpURL(), "oauth"
	c, err := s.Create(ctx, "o1", "admin", Input{Kind: KindMCP, Name: "Remote", Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	if c.OAuth == nil || !c.OAuth.NeedsSignIn || len(c.Tools) != 0 {
		t.Fatalf("a new OAuth connector should wait for sign-in: %+v", c.OAuth)
	}
	authURL, _, err := s.OAuthStart(ctx, "o1", "admin", c.ID)
	if err != nil {
		t.Fatal(err)
	}
	state, _ := f.authorize(authURL)
	if _, id, err := s.OAuthCallback(ctx, state, "code-1"); err != nil || id != c.ID {
		t.Fatalf("callback: %v", err)
	}
	c, err = s.Get(ctx, "o1", "admin", c.ID)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func runEcho(t *testing.T, s *Service, id string) (Output, error) {
	t.Helper()
	tools, err := s.Bind(context.Background(), "o1", []Ref{{Connector: id}})
	if err != nil || len(tools) != 1 {
		t.Fatalf("bind: %v %d", err, len(tools))
	}
	return tools[0].Run(context.Background(), json.RawMessage(`{}`))
}

func TestOAuthFullFlow(t *testing.T) {
	s, _ := oauthService(t)
	f := newFakeOAuth(t)
	c := signIn(t, s, f, Config{})
	if c.OAuth == nil || !c.OAuth.Connected || c.OAuth.NeedsSignIn || c.Error != "" || len(c.Tools) != 1 || c.Tools[0].Name != "echo" {
		t.Fatalf("after sign-in: %+v error=%q tools=%d", c.OAuth, c.Error, len(c.Tools))
	}
	if f.registered != 1 {
		t.Fatalf("registered %d times", f.registered)
	}
	q := f.lastReq
	if q.Get("response_type") != "code" || q.Get("client_id") != "client-1" || q.Get("code_challenge_method") != "S256" ||
		q.Get("resource") != f.mcpURL() || q.Get("scope") != "tools" ||
		q.Get("redirect_uri") != "http://mercury.test/api/v1/connectors/oauth/callback" {
		t.Fatalf("authorization request: %v", q)
	}
	out, err := runEcho(t, s, c.ID)
	if err != nil || out.Text != "pong" {
		t.Fatalf("run: %q %v", out.Text, err)
	}
	// The token set is sealed, never stored or shown in clear.
	var enc []byte
	var hint string
	s.db.R.QueryRow(`SELECT enc_auth, auth_hint FROM connectors WHERE id = ?`, c.ID).Scan(&enc, &hint)
	if len(enc) == 0 || hint != "" || strings.Contains(string(enc), "access-token") {
		t.Fatalf("stored secret: hint=%q", hint)
	}
	raw, _ := json.Marshal(c)
	if strings.Contains(string(raw), "access-token") || strings.Contains(string(raw), "refresh-token") {
		t.Fatal("tokens in the connector JSON")
	}
}

func TestOAuthStateIsSingleUseAndBound(t *testing.T) {
	s, _ := oauthService(t)
	f := newFakeOAuth(t)
	ctx := context.Background()
	c, _ := s.Create(ctx, "o1", "admin", Input{Kind: KindMCP, Name: "R", Config: Config{URL: f.mcpURL(), Auth: "oauth"}})
	if _, _, err := s.OAuthStart(ctx, "o1", "editor", c.ID); err == nil {
		t.Fatal("an editor started a sign-in")
	}
	authURL, _, err := s.OAuthStart(ctx, "o1", "admin", c.ID)
	if err != nil {
		t.Fatal(err)
	}
	state, _ := f.authorize(authURL)
	if _, _, err := s.OAuthCallback(ctx, "wrong-state", "code-1"); err == nil {
		t.Fatal("unknown state accepted")
	}
	if _, _, err := s.OAuthCallback(ctx, state, "bad-code"); err == nil {
		t.Fatal("bad code accepted")
	} else if strings.Contains(err.Error(), "bad-code") {
		t.Fatalf("code in error: %v", err)
	}
	if _, _, err := s.OAuthCallback(ctx, state, "code-1"); err == nil {
		t.Fatal("state used twice")
	}
	// Expired state.
	s2, clk := oauthService(t)
	f2 := newFakeOAuth(t)
	c2, _ := s2.Create(ctx, "o1", "admin", Input{Kind: KindMCP, Name: "R", Config: Config{URL: f2.mcpURL(), Auth: "oauth"}})
	authURL, _, _ = s2.OAuthStart(ctx, "o1", "admin", c2.ID)
	state, _ = f2.authorize(authURL)
	clk.add(11 * time.Minute)
	if _, _, err := s2.OAuthCallback(ctx, state, "code-1"); err == nil {
		t.Fatal("expired state accepted")
	}
}

func TestOAuthRefreshBeforeExpiry(t *testing.T) {
	s, clk := oauthService(t)
	f := newFakeOAuth(t)
	f.expiresIn = 300
	c := signIn(t, s, f, Config{})
	f.mu.Lock()
	first := f.access
	f.mu.Unlock()
	clk.add(2 * time.Minute)
	if _, err := runEcho(t, s, c.ID); err != nil {
		t.Fatal(err)
	}
	if f.refreshes != 0 {
		t.Fatalf("refreshed too early: %d", f.refreshes)
	}
	clk.add(2*time.Minute + 30*time.Second) // inside the last minute
	out, err := runEcho(t, s, c.ID)
	if err != nil || out.Text != "pong" {
		t.Fatalf("run: %q %v", out.Text, err)
	}
	if f.refreshes != 1 || f.access == first {
		t.Fatalf("refreshes=%d", f.refreshes)
	}
	if f.lastResBody.Get("resource") != f.mcpURL() {
		t.Fatalf("refresh without resource: %v", f.lastResBody)
	}
}

func TestOAuthRefreshOnUnauthorizedOnce(t *testing.T) {
	s, _ := oauthService(t)
	f := newFakeOAuth(t)
	c := signIn(t, s, f, Config{})
	// The server forgets the access token (revoked) though it has not expired.
	f.mu.Lock()
	f.access = "revoked-elsewhere"
	f.mu.Unlock()
	f.mu.Lock()
	f.access = "" // the endpoint refuses everything until a refresh
	f.mu.Unlock()
	out, err := runEcho(t, s, c.ID)
	if err != nil || out.Text != "pong" {
		t.Fatalf("run after 401: %q %v", out.Text, err)
	}
	if f.refreshes != 1 {
		t.Fatalf("refreshes = %d, want 1", f.refreshes)
	}
}

func TestOAuthSignInAgainWhenRefreshFails(t *testing.T) {
	s, clk := oauthService(t)
	f := newFakeOAuth(t)
	f.expiresIn = 120
	c := signIn(t, s, f, Config{})
	f.mu.Lock()
	f.badRefresh = true
	oldAccess, oldRefresh := f.access, f.refresh
	f.mu.Unlock()
	clk.add(10 * time.Minute)
	out, err := runEcho(t, s, c.ID)
	var fl *Failure
	if err == nil || !errors.As(err, &fl) || fl.Code != CodeSignIn {
		t.Fatalf("want a sign-in failure, got %q %v", out.Text, err)
	}
	for _, secret := range []string{oldAccess, oldRefresh} {
		if strings.Contains(err.Error(), secret) || strings.Contains(Describe(err), secret) {
			t.Fatal("token in error text")
		}
	}
	got, _ := s.Get(context.Background(), "o1", "admin", c.ID)
	if got.OAuth == nil || !got.OAuth.NeedsSignIn || !strings.HasPrefix(got.Error, CodeSignIn) {
		t.Fatalf("connector should ask for sign-in: %+v %q", got.OAuth, got.Error)
	}
	// Signing in again repairs it.
	f.mu.Lock()
	f.badRefresh = false
	f.mu.Unlock()
	authURL, _, err := s.OAuthStart(context.Background(), "o1", "admin", c.ID)
	if err != nil {
		t.Fatal(err)
	}
	state, _ := f.authorize(authURL)
	if f.registered != 1 {
		t.Fatalf("registered again: %d", f.registered)
	}
	if _, _, err := s.OAuthCallback(context.Background(), state, "code-1"); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Get(context.Background(), "o1", "admin", c.ID)
	if got.Error != "" || got.OAuth.NeedsSignIn {
		t.Fatalf("still broken: %+v %q", got.OAuth, got.Error)
	}
	if out, err := runEcho(t, s, c.ID); err != nil || out.Text != "pong" {
		t.Fatalf("run: %q %v", out.Text, err)
	}
}

func TestOAuthTokenNeverInOutput(t *testing.T) {
	s, _ := oauthService(t)
	f := newFakeOAuth(t)
	f.echoToken = true
	c := signIn(t, s, f, Config{})
	out, err := runEcho(t, s, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.Text, "access-token") || !strings.Contains(out.Text, "[secret]") {
		t.Fatalf("output %q", out.Text)
	}
}

func TestOAuthDiscoveryWithoutHeaderAndConfiguredClient(t *testing.T) {
	s, _ := oauthService(t)
	f := newFakeOAuth(t)
	f.withHeader = false
	c := signIn(t, s, f, Config{OAuthClientID: "my-client", OAuthScope: "custom"})
	if f.registered != 0 {
		t.Fatal("registered although a client ID was configured")
	}
	if f.lastReq.Get("client_id") != "my-client" || f.lastReq.Get("scope") != "custom" {
		t.Fatalf("authorization request: %v", f.lastReq)
	}
	if out, err := runEcho(t, s, c.ID); err != nil || out.Text != "pong" {
		t.Fatalf("run: %q %v", out.Text, err)
	}
}

func TestOAuthChangingAddressForgetsTokens(t *testing.T) {
	s, _ := oauthService(t)
	f := newFakeOAuth(t)
	c := signIn(t, s, f, Config{})
	other := newFakeOAuth(t)
	got, err := s.Update(context.Background(), "o1", "admin", c.ID, Input{Name: "R", Config: Config{URL: other.mcpURL(), Auth: "oauth"}})
	if err != nil {
		t.Fatal(err)
	}
	if got.OAuth == nil || got.OAuth.Connected || !got.OAuth.NeedsSignIn || len(got.Tools) != 0 {
		t.Fatalf("tokens followed a new address: %+v", got.OAuth)
	}
	// A secret typed into an OAuth connector is ignored.
	sec := `{"m":"mercury-oauth-v1","te":"http://evil","at":"x"}`
	got, err = s.Update(context.Background(), "o1", "admin", c.ID, Input{Name: "R", Config: Config{URL: other.mcpURL(), Auth: "oauth"}, Secret: &sec})
	if err != nil || got.OAuth.Connected {
		t.Fatalf("secret accepted: %v", err)
	}
}

func TestOAuthRenameKeepsRefreshedTokens(t *testing.T) {
	s, clk := oauthService(t)
	f := newFakeOAuth(t)
	f.expiresIn = 120
	c := signIn(t, s, f, Config{})
	clk.add(5 * time.Minute)
	if _, err := runEcho(t, s, c.ID); err != nil { // refreshes
		t.Fatal(err)
	}
	if _, err := s.Update(context.Background(), "o1", "admin", c.ID, Input{Name: "Renamed", Config: Config{URL: f.mcpURL(), Auth: "oauth"}}); err != nil {
		t.Fatal(err)
	}
	if out, err := runEcho(t, s, c.ID); err != nil || out.Text != "pong" {
		t.Fatalf("run: %q %v", out.Text, err)
	}
	if f.refreshes != 1 {
		t.Fatalf("refreshes = %d", f.refreshes)
	}
}

func TestOAuthNotForOtherKinds(t *testing.T) {
	s, _ := oauthService(t)
	ctx := context.Background()
	if _, err := s.Create(ctx, "o1", "admin", Input{Kind: KindOpenAPI, Name: "x", Spec: "{}", Config: Config{Auth: "oauth"}}); err == nil {
		t.Fatal("oauth accepted for OpenAPI")
	}
}
