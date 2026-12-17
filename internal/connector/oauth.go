package connector

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"mercury/internal/identity"
)

// Sign-in to remote MCP servers with OAuth, following the MCP authorization
// rules: the 401 answer (or a well-known address) names the protected-resource
// metadata, that names the authorization server (RFC 9728), whose metadata
// (RFC 8414 or OpenID discovery) gives the endpoints; Mercury registers itself
// as a client when it has none (RFC 7591) and runs the authorization code flow
// with PKCE and the `resource` parameter (RFC 8707).
//
// The token set is sealed in the connector's secret like any other secret.
// Every call goes through the egress client, and nothing from a token
// endpoint is echoed into an error except its short error code.

const (
	oauthFlowTTL      = 10 * time.Minute
	oauthSkew         = 60 * time.Second
	oauthMaxMetadata  = 256 << 10
	oauthMaxFlows     = 20 // open sign-ins per orbit
	oauthStatePrefix  = "mercury-oauth-v1"
	signInRequiredMsg = "sign in again to use this server"
	// CodeSignIn is the Failure code of a connector that needs a (new) sign-in.
	CodeSignIn = "sign_in_required"
)

// oauthState is the sealed token set of a connector signed in through OAuth.
type oauthState struct {
	Marker        string `json:"m"`
	Access        string `json:"at,omitempty"`
	Refresh       string `json:"rt,omitempty"`
	Expires       int64  `json:"exp,omitempty"` // unix ms; 0 when the server gave no lifetime
	TokenEndpoint string `json:"te"`
	ClientID      string `json:"ci"`
	ClientSecret  string `json:"cs,omitempty"`
	AuthMethod    string `json:"am,omitempty"` // none | client_secret_post | client_secret_basic
	Resource      string `json:"res"`
	Issuer        string `json:"iss"`
	RedirectURI   string `json:"ru"`
}

func parseOAuthState(secret string) (*oauthState, bool) {
	if !strings.HasPrefix(secret, "{") {
		return nil, false
	}
	var st oauthState
	if json.Unmarshal([]byte(secret), &st) != nil || st.Marker != oauthStatePrefix || st.TokenEndpoint == "" {
		return nil, false
	}
	return &st, true
}

func (st *oauthState) encode() string {
	st.Marker = oauthStatePrefix
	b, _ := json.Marshal(st) //nolint:gosec // the token set is encrypted before it is stored
	return string(b)
}

// hidden lists the values that must never reach a log or an error.
func (st *oauthState) hidden() string {
	return strings.Join([]string{st.Access, st.Refresh, st.ClientSecret}, "\x00")
}

// oauthFlow is what survives the trip to the authorization server.
type oauthFlow struct {
	Verifier string      `json:"v"`
	Client   *oauthState `json:"c"`
}

// OAuthStatus tells the console where a connector's sign-in stands.
type OAuthStatus struct {
	Connected   bool   `json:"connected"`
	NeedsSignIn bool   `json:"needs_sign_in"`
	Issuer      string `json:"issuer,omitempty"`
}

func (c *Connector) oauthStatus() *OAuthStatus {
	if c.Config.Auth != "oauth" {
		return nil
	}
	return &OAuthStatus{Connected: c.HasSecret, NeedsSignIn: !c.HasSecret || strings.HasPrefix(c.Error, CodeSignIn)}
}

func signInFailure() *Failure { return &Failure{Code: CodeSignIn, Detail: signInRequiredMsg} }

type authServer struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	RegistrationEndpoint  string   `json:"registration_endpoint"`
	CodeChallengeMethods  []string `json:"code_challenge_methods_supported"`
	AuthMethods           []string `json:"token_endpoint_auth_methods_supported"`
}

var (
	headerParam = regexp.MustCompile(`(\w+)="([^"]*)"`)
	errCodeRe   = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)
)

// getJSON reads a small JSON document through the egress client.
func (s *Service) getJSON(ctx context.Context, u string, v any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Mercury")
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, reachFailure(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, oauthMaxMetadata))
	if err != nil {
		return 0, reachFailure(err)
	}
	if err := json.Unmarshal(body, v); err != nil {
		return resp.StatusCode, &Failure{Code: "oauth_metadata", Detail: "a metadata document is not valid JSON"}
	}
	return resp.StatusCode, nil
}

func httpAddr(u string) (*url.URL, bool) {
	pu, err := url.Parse(u)
	if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" || pu.User != nil {
		return nil, false
	}
	return pu, true
}

type discovery struct {
	server   authServer
	resource string
	scope    string
}

// discover finds the authorization server of an MCP server.
func (s *Service) discover(ctx context.Context, mcpURL string) (*discovery, error) {
	mu, ok := httpAddr(mcpURL)
	if !ok {
		return nil, &Failure{Code: "oauth_metadata", Detail: "the server address is not an http or https address"}
	}
	d := &discovery{resource: canonicalResource(mu)}

	// 1. An unauthenticated request shows what the server asks for.
	var metaURL string
	probe, _ := json.Marshal(rpc(1, "initialize", map[string]any{"protocolVersion": mcpProtocol, "capabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "Mercury", "version": "0.1"}}))
	if req, err := http.NewRequestWithContext(ctx, http.MethodPost, mcpURL, bytes.NewReader(probe)); err == nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("User-Agent", "Mercury")
		resp, err := s.client.Do(req)
		if err != nil {
			return nil, reachFailure(err)
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized {
			for _, m := range headerParam.FindAllStringSubmatch(resp.Header.Get("WWW-Authenticate"), -1) {
				switch strings.ToLower(m[1]) {
				case "resource_metadata":
					metaURL = m[2]
				case "scope":
					d.scope = m[2]
				}
			}
		}
	}

	// 2. Protected-resource metadata (RFC 9728).
	var prm struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
		ScopesSupported      []string `json:"scopes_supported"`
	}
	candidates := []string{}
	if metaURL != "" {
		if _, ok := httpAddr(metaURL); ok {
			candidates = append(candidates, metaURL)
		}
	}
	origin := mu.Scheme + "://" + mu.Host
	if p := strings.TrimRight(mu.EscapedPath(), "/"); p != "" {
		candidates = append(candidates, origin+"/.well-known/oauth-protected-resource"+p)
	}
	candidates = append(candidates, origin+"/.well-known/oauth-protected-resource")
	found := false
	for _, u := range candidates {
		prm.AuthorizationServers = nil
		code, err := s.getJSON(ctx, u, &prm)
		if err != nil {
			var f *Failure
			if errors.As(err, &f) && f.Code == "oauth_metadata" {
				continue
			}
			return nil, err
		}
		if code == http.StatusOK && len(prm.AuthorizationServers) > 0 {
			found = true
			break
		}
	}
	issuer := origin // servers from before the resource metadata rule are their own authorization server
	if found {
		if prm.Resource != "" {
			if ru, ok := httpAddr(prm.Resource); !ok || ru.Scheme+"://"+ru.Host != origin {
				return nil, &Failure{Code: "oauth_metadata", Detail: "the resource metadata describes a different server"}
			}
		}
		issuer = strings.TrimRight(prm.AuthorizationServers[0], "/")
		if d.scope == "" {
			d.scope = strings.Join(prm.ScopesSupported, " ")
		}
	}
	iu, ok := httpAddr(issuer)
	if !ok {
		return nil, &Failure{Code: "oauth_metadata", Detail: "the authorization server address is not an http or https address"}
	}

	// 3. Authorization server metadata (RFC 8414, then OpenID discovery).
	iorigin := iu.Scheme + "://" + iu.Host
	ipath := strings.TrimRight(iu.EscapedPath(), "/")
	urls := []string{iorigin + "/.well-known/oauth-authorization-server" + ipath}
	if ipath != "" {
		urls = append(urls, iorigin+"/.well-known/openid-configuration"+ipath)
	}
	urls = append(urls, strings.TrimRight(issuer, "/")+"/.well-known/openid-configuration")
	for _, u := range urls {
		var as authServer
		code, err := s.getJSON(ctx, u, &as)
		if err != nil {
			var f *Failure
			if errors.As(err, &f) && f.Code == "oauth_metadata" {
				continue
			}
			return nil, err
		}
		if code != http.StatusOK {
			continue
		}
		if strings.TrimRight(as.Issuer, "/") != strings.TrimRight(issuer, "/") {
			return nil, &Failure{Code: "oauth_metadata", Detail: "the authorization server names a different issuer than it was found under"}
		}
		if _, ok := httpAddr(as.AuthorizationEndpoint); !ok {
			return nil, &Failure{Code: "oauth_metadata", Detail: "the authorization server has no usable authorization endpoint"}
		}
		if _, ok := httpAddr(as.TokenEndpoint); !ok {
			return nil, &Failure{Code: "oauth_metadata", Detail: "the authorization server has no usable token endpoint"}
		}
		if as.RegistrationEndpoint != "" {
			if _, ok := httpAddr(as.RegistrationEndpoint); !ok {
				as.RegistrationEndpoint = ""
			}
		}
		if len(as.CodeChallengeMethods) > 0 && !contains(as.CodeChallengeMethods, "S256") {
			return nil, &Failure{Code: "oauth_metadata", Detail: "the authorization server does not support PKCE (S256)"}
		}
		d.server = as
		return d, nil
	}
	return nil, &Failure{Code: "oauth_metadata", Detail: "the server does not describe how to sign in (no authorization server metadata found)"}
}

// canonicalResource is the address sent as the `resource` parameter: the
// server's address without a fragment or trailing slash on an empty path.
func canonicalResource(u *url.URL) string {
	c := *u
	c.Fragment, c.RawQuery = "", ""
	s := c.String()
	if c.Path == "/" {
		s = strings.TrimSuffix(s, "/")
	}
	return s
}

// register obtains a client ID from the authorization server (RFC 7591).
func (s *Service) register(ctx context.Context, d *discovery, redirect string) (id, secret, method string, err error) {
	body, _ := json.Marshal(map[string]any{
		"client_name":                "Mercury",
		"redirect_uris":              []string{redirect},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.server.RegistrationEndpoint, bytes.NewReader(body))
	if err != nil {
		return "", "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Mercury")
	resp, err := s.client.Do(req)
	if err != nil {
		return "", "", "", reachFailure(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, oauthMaxMetadata))
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return "", "", "", &Failure{Code: "oauth_registration", Detail: oauthDetail(raw, resp.StatusCode, "")}
	}
	var out struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		AuthMethod   string `json:"token_endpoint_auth_method"`
	}
	if json.Unmarshal(raw, &out) != nil || out.ClientID == "" {
		return "", "", "", &Failure{Code: "oauth_registration", Detail: "the authorization server did not return a client ID"}
	}
	method = out.AuthMethod
	switch method {
	case "none", "client_secret_post", "client_secret_basic":
	default:
		method = "none"
		if out.ClientSecret != "" {
			method = "client_secret_basic"
		}
	}
	return out.ClientID, out.ClientSecret, method, nil
}

// oauthDetail makes a short, safe description of an error answer: only the
// standard error fields are used, never the raw body.
func oauthDetail(raw []byte, status int, hide string) string {
	var e struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(raw, &e)
	msg := fmt.Sprintf("status %d", status)
	if errCodeRe.MatchString(e.Error) {
		msg = e.Error
		if d := strings.TrimSpace(e.Description); d != "" {
			msg += ": " + short(hideSecret(d, hide), 200)
		}
	}
	return msg
}

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func pkce() (verifier, challenge string) {
	verifier = randomToken(48)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

func flowAD(state string) []byte { return []byte("connector-oauth:" + state) }

func (s *Service) callback() string {
	return strings.TrimRight(s.publicURL, "/") + "/api/v1/connectors/oauth/callback"
}

// OAuthStart begins (or restarts) the sign-in of an MCP connector and returns
// the address to send the admin's browser to, with the state that the
// callback will present.
func (s *Service) OAuthStart(ctx context.Context, orbitID, actor, id string) (authURL, state string, err error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return "", "", err
	}
	c, err := s.load(ctx, orbitID, id)
	if err != nil {
		return "", "", err
	}
	if c.Kind != KindMCP || c.Config.Auth != "oauth" {
		return "", "", validation("auth", "not_oauth", "this connector does not sign in with OAuth")
	}
	if s.publicURL == "" {
		return "", "", &Failure{Code: "oauth_unavailable", Detail: "the public address of Mercury is not set"}
	}
	if err := s.open(ctx, c); err != nil {
		return "", "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	d, err := s.discover(ctx, c.Config.URL)
	if err != nil {
		return "", "", scrubErr(err, "")
	}
	redirect := s.callback()
	client := &oauthState{TokenEndpoint: d.server.TokenEndpoint, Resource: d.resource, Issuer: strings.TrimRight(d.server.Issuer, "/"),
		RedirectURI: redirect, AuthMethod: "none"}
	switch old, ok := parseOAuthState(c.secret); {
	case c.Config.OAuthClientID != "":
		client.ClientID = c.Config.OAuthClientID
	case ok && old.Issuer == client.Issuer && old.RedirectURI == redirect && old.ClientID != "":
		// Signing in again keeps the client registered the first time.
		client.ClientID, client.ClientSecret, client.AuthMethod = old.ClientID, old.ClientSecret, old.AuthMethod
	default:
		if d.server.RegistrationEndpoint == "" {
			return "", "", &Failure{Code: "oauth_registration", Detail: "the server cannot register clients: enter a client ID for it"}
		}
		client.ClientID, client.ClientSecret, client.AuthMethod, err = s.register(ctx, d, redirect)
		if err != nil {
			return "", "", scrubErr(err, client.ClientSecret)
		}
	}
	verifier, challenge := pkce()
	state = randomToken(32)
	au, _ := url.Parse(d.server.AuthorizationEndpoint)
	q := au.Query()
	q.Set("response_type", "code")
	q.Set("client_id", client.ClientID)
	q.Set("redirect_uri", redirect)
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("resource", d.resource)
	scope := c.Config.OAuthScope
	if scope == "" {
		scope = d.scope
	}
	if scope != "" {
		q.Set("scope", scope)
	}
	au.RawQuery = q.Encode()

	data, _ := json.Marshal(oauthFlow{Verifier: verifier, Client: client})
	dek, err := s.dek(ctx, orbitID)
	if err != nil {
		return "", "", err
	}
	enc, err := s.keys.Encrypt(dek, data, flowAD(state))
	if err != nil {
		return "", "", err
	}
	now := s.now()
	_, _ = s.db.W.ExecContext(ctx, `DELETE FROM connector_oauth_flows WHERE expires_at < ?`, now.UnixMilli())
	var open int
	_ = s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM connector_oauth_flows WHERE orbit_id = ?`, orbitID).Scan(&open)
	if open >= oauthMaxFlows {
		return "", "", &Failure{Code: "oauth_busy", Detail: "too many sign-ins are open; wait a few minutes"}
	}
	if _, err := s.db.W.ExecContext(ctx, `INSERT INTO connector_oauth_flows(state, orbit_id, connector_id, account_id, enc_data, expires_at)
		VALUES (?, ?, ?, ?, ?, ?)`, state, orbitID, id, actor, enc, now.Add(oauthFlowTTL).UnixMilli()); err != nil {
		return "", "", err
	}
	return au.String(), state, nil
}

// OAuthCallback finishes a sign-in: it trades the code for tokens, seals
// them in the connector and reads the server's tools. state must match the
// one the browser holds in its cookie; the caller checks that.
func (s *Service) OAuthCallback(ctx context.Context, state, code string) (orbitID, connectorID string, err error) {
	var enc []byte
	var actor string
	var expires int64
	err = s.db.W.QueryRowContext(ctx, `DELETE FROM connector_oauth_flows WHERE state = ? RETURNING orbit_id, connector_id, account_id, enc_data, expires_at`,
		state).Scan(&orbitID, &connectorID, &actor, &enc, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", &Failure{Code: "oauth_state", Detail: "this sign-in is unknown or has expired"}
	}
	if err != nil {
		return "", "", err
	}
	if s.now().UnixMilli() > expires {
		return orbitID, connectorID, &Failure{Code: "oauth_state", Detail: "this sign-in has expired"}
	}
	dek, err := s.dek(ctx, orbitID)
	if err != nil {
		return orbitID, connectorID, err
	}
	plain, err := s.keys.Decrypt(dek, enc, flowAD(state))
	if err != nil {
		return orbitID, connectorID, err
	}
	var fl oauthFlow
	if json.Unmarshal(plain, &fl) != nil || fl.Client == nil {
		return orbitID, connectorID, &Failure{Code: "oauth_state", Detail: "this sign-in is damaged"}
	}
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return orbitID, connectorID, err
	}
	c, err := s.load(ctx, orbitID, connectorID)
	if err != nil {
		return orbitID, connectorID, err
	}
	if c.Config.Auth != "oauth" || c.Kind != KindMCP {
		return orbitID, connectorID, &Failure{Code: "oauth_state", Detail: "the connector no longer signs in with OAuth"}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	st := fl.Client
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {st.RedirectURI},
		"code_verifier": {fl.Verifier}, "resource": {st.Resource}}
	if err := s.tokenRequest(ctx, st, form); err != nil {
		return orbitID, connectorID, scrubErr(err, st.hidden())
	}
	if err := s.storeOAuth(ctx, c, st); err != nil {
		return orbitID, connectorID, err
	}
	s.mcp.drop(c.ID)
	// Read the tools now that the server lets Mercury in.
	if _, err := s.Refresh(ctx, orbitID, actor, connectorID); err != nil {
		return orbitID, connectorID, err
	}
	return orbitID, connectorID, nil
}

// tokenRequest posts to the token endpoint and updates st with the answer.
func (s *Service) tokenRequest(ctx context.Context, st *oauthState, form url.Values) error {
	if st.AuthMethod != "client_secret_basic" {
		form.Set("client_id", st.ClientID)
	}
	if st.AuthMethod == "client_secret_post" && st.ClientSecret != "" {
		form.Set("client_secret", st.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, st.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Mercury")
	if st.AuthMethod == "client_secret_basic" {
		req.SetBasicAuth(url.QueryEscape(st.ClientID), url.QueryEscape(st.ClientSecret))
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return reachFailure(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, oauthMaxMetadata))
	if err != nil {
		return reachFailure(err)
	}
	if resp.StatusCode != http.StatusOK {
		detail := oauthDetail(raw, resp.StatusCode, st.hidden())
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		if resp.StatusCode >= 500 {
			return &Failure{Code: "server_error", Detail: detail}
		}
		if form.Get("grant_type") == "refresh_token" && (e.Error == "invalid_grant" || e.Error == "invalid_client" || e.Error == "unauthorized_client" ||
			resp.StatusCode == http.StatusUnauthorized) {
			return &Failure{Code: CodeSignIn, Detail: signInRequiredMsg}
		}
		return &Failure{Code: "oauth_token", Detail: detail}
	}
	var out struct {
		AccessToken  string `json:"access_token"`
		TokenType    string `json:"token_type"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if json.Unmarshal(raw, &out) != nil || out.AccessToken == "" {
		return &Failure{Code: "oauth_token", Detail: "the token endpoint did not return an access token"}
	}
	if out.TokenType != "" && !strings.EqualFold(out.TokenType, "bearer") {
		return &Failure{Code: "oauth_token", Detail: "the token endpoint returned a token type other than Bearer"}
	}
	st.Access = out.AccessToken
	if out.RefreshToken != "" {
		st.Refresh = out.RefreshToken
	}
	st.Expires = 0
	if out.ExpiresIn > 0 {
		st.Expires = s.now().Add(time.Duration(out.ExpiresIn) * time.Second).UnixMilli()
	}
	return nil
}

// storeOAuth seals the token set into the connector and clears a pending
// "sign in" notice.
func (s *Service) storeOAuth(ctx context.Context, c *Connector, st *oauthState) error {
	dek, err := s.dek(ctx, c.orbitID)
	if err != nil {
		return err
	}
	enc, err := s.keys.Encrypt(dek, []byte(st.encode()), secretAD(c.ID))
	if err != nil {
		return err
	}
	_, err = s.db.W.ExecContext(ctx, `UPDATE connectors SET enc_auth = ?, auth_hint = '', error = CASE WHEN error LIKE 'sign_in_required%' THEN '' ELSE error END
		WHERE id = ? AND orbit_id = ?`, enc, c.ID, c.orbitID)
	return err
}

var oauthLocks sync.Map // connector ID -> *sync.Mutex

func oauthLock(id string) *sync.Mutex {
	m, _ := oauthLocks.LoadOrStore(id, new(sync.Mutex))
	return m.(*sync.Mutex)
}

// oauthToken returns an access token for the connector, refreshing it when it
// is about to expire. rejected names a token the server just refused: it is
// replaced even if it looks valid (unless another call already did).
func (s *Service) oauthToken(ctx context.Context, orbitID, id, rejected string) (string, error) {
	mu := oauthLock(id)
	mu.Lock()
	defer mu.Unlock()
	c, err := s.load(ctx, orbitID, id)
	if err != nil {
		return "", &Failure{Code: "not_found", Detail: "the connector is gone"}
	}
	if !c.HasSecret {
		return "", signInFailure()
	}
	if err := s.open(ctx, c); err != nil {
		return "", err
	}
	st, ok := parseOAuthState(c.secret)
	if !ok {
		return "", signInFailure()
	}
	fresh := st.Access != "" && st.Access != rejected && (st.Expires == 0 || s.now().Add(oauthSkew).UnixMilli() < st.Expires)
	if fresh {
		return st.Access, nil
	}
	if st.Refresh == "" {
		s.markSignIn(ctx, c)
		return "", signInFailure()
	}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {st.Refresh}, "resource": {st.Resource}}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	hidden := st.hidden()
	if err := s.tokenRequest(ctx, st, form); err != nil {
		err = scrubErr(err, hidden)
		var f *Failure
		if errors.As(err, &f) && f.Code == CodeSignIn {
			s.markSignIn(ctx, c)
		}
		return "", err
	}
	if err := s.storeOAuth(ctx, c, st); err != nil {
		return "", err
	}
	return st.Access, nil
}

// markSignIn records that the stored sign-in no longer works, so the console
// offers "sign in again".
func (s *Service) markSignIn(ctx context.Context, c *Connector) {
	_, _ = s.db.W.ExecContext(context.WithoutCancel(ctx), `UPDATE connectors SET error = ? WHERE id = ? AND orbit_id = ?`,
		(&Failure{Code: CodeSignIn, Detail: signInRequiredMsg}).Error(), c.ID, c.orbitID)
}

// tokenFunc is how an MCP client asks for the connector's access token.
func (s *Service) tokenFunc(c *Connector) func(ctx context.Context, rejected string) (string, error) {
	if c.Config.Auth != "oauth" {
		return nil
	}
	orbitID, id := c.orbitID, c.ID
	return func(ctx context.Context, rejected string) (string, error) {
		return s.oauthToken(ctx, orbitID, id, rejected)
	}
}

// secrets returns every value that must stay out of text shown to people,
// separated by NUL.
func (c *Connector) secrets() string {
	if c.Kind == KindPlugin {
		return pluginSecrets(c)
	}
	if c.Kind == KindMCPStdio {
		return stdioSecrets(c.secret)
	}
	if st, ok := parseOAuthState(c.secret); ok {
		return st.hidden()
	}
	return c.secret
}
