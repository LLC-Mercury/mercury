// Package oidc is a small OpenID Connect relying party: discovery, the
// authorization-code flow with PKCE, a JWKS cache and ID-token verification
// (RS256 and ES256), written on the standard library. It talks to one
// admin-configured issuer through the HTTP client it is given, so the egress
// policy of the caller applies to every request.
package oidc

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Errors a caller can tell apart.
var (
	// ErrToken means the ID token did not pass verification.
	ErrToken = errors.New("oidc: invalid id token")
	// ErrExchange means the provider refused the code or returned no ID token.
	ErrExchange = errors.New("oidc: code exchange failed")
)

const (
	maxBody    = 1 << 20
	leeway     = 60 * time.Second
	cacheTTL   = time.Hour
	refetchGap = 30 * time.Second // minimum gap between JWKS refetches for unknown keys
)

// Config describes the issuer and this application's registration with it.
type Config struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURL  string
	Scopes       []string // default: openid email profile
}

// Claims are the ID-token claims Mercury uses.
type Claims struct {
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
	Locale        string
}

// Provider talks to one issuer. It is safe for concurrent use.
type Provider struct {
	cfg    Config
	client *http.Client
	now    func() time.Time

	mu      sync.Mutex
	disco   *discovery
	discoAt time.Time
	keys    map[string]any // kid -> *rsa.PublicKey | *ecdsa.PublicKey
	keysAt  time.Time
	fetchAt time.Time
}

type discovery struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	JWKSURI               string   `json:"jwks_uri"`
	AuthMethods           []string `json:"token_endpoint_auth_methods_supported"`
}

// New returns a provider. client is the egress client; now may be nil.
func New(cfg Config, client *http.Client, now func() time.Time) *Provider {
	if now == nil {
		now = time.Now
	}
	cfg.Issuer = strings.TrimRight(cfg.Issuer, "/")
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{"openid", "email", "profile"}
	}
	return &Provider{cfg: cfg, client: client, now: now}
}

// Issuer returns the configured issuer URL (no trailing slash).
func (p *Provider) Issuer() string { return p.cfg.Issuer }

// PKCE returns a random code verifier and its S256 challenge.
func PKCE(random func(n int) string) (verifier, challenge string) {
	verifier = random(32)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

func (p *Provider) getJSON(ctx context.Context, rawURL string, dst any) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("oidc: %s answered %d", req.URL.Host, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(dst)
}

func httpURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil
}

// discover returns the cached discovery document, fetching it when stale.
func (p *Provider) discover(ctx context.Context) (*discovery, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.disco != nil && p.now().Sub(p.discoAt) < cacheTTL {
		return p.disco, nil
	}
	var d discovery
	if err := p.getJSON(ctx, p.cfg.Issuer+"/.well-known/openid-configuration", &d); err != nil {
		if p.disco != nil {
			return p.disco, nil // keep working on the old document while the issuer is down
		}
		return nil, fmt.Errorf("oidc discovery: %w", err)
	}
	// The document must describe the issuer we asked about (RFC 8414 / OIDC Discovery 4.3).
	if strings.TrimRight(d.Issuer, "/") != p.cfg.Issuer {
		return nil, errors.New("oidc discovery: issuer in the document does not match the configured issuer")
	}
	if !httpURL(d.AuthorizationEndpoint) || !httpURL(d.TokenEndpoint) || !httpURL(d.JWKSURI) {
		return nil, errors.New("oidc discovery: incomplete document")
	}
	p.disco, p.discoAt = &d, p.now()
	return p.disco, nil
}

// AuthURL builds the address the browser is sent to.
func (p *Provider) AuthURL(ctx context.Context, state, nonce, challenge string) (string, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return "", err
	}
	u, _ := url.Parse(d.AuthorizationEndpoint)
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", p.cfg.ClientID)
	q.Set("redirect_uri", p.cfg.RedirectURL)
	q.Set("scope", strings.Join(p.cfg.Scopes, " "))
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Exchange trades an authorization code for an ID token and verifies it.
func (p *Provider) Exchange(ctx context.Context, code, verifier, nonce string) (*Claims, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return nil, err
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {p.cfg.RedirectURL},
		"code_verifier": {verifier},
	}
	useBasic := true
	if len(d.AuthMethods) > 0 {
		useBasic = false
		for _, m := range d.AuthMethods {
			if m == "client_secret_basic" {
				useBasic = true
			}
		}
	}
	if p.cfg.ClientSecret == "" || !useBasic {
		form.Set("client_id", p.cfg.ClientID)
		if p.cfg.ClientSecret != "" {
			form.Set("client_secret", p.cfg.ClientSecret)
		}
	}
	rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, d.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if p.cfg.ClientSecret != "" && useBasic {
		req.SetBasicAuth(url.QueryEscape(p.cfg.ClientID), url.QueryEscape(p.cfg.ClientSecret))
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrExchange, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: token endpoint answered %d", ErrExchange, resp.StatusCode)
	}
	var tok struct {
		IDToken string `json:"id_token"`
	}
	if err := json.Unmarshal(body, &tok); err != nil || tok.IDToken == "" {
		return nil, fmt.Errorf("%w: no id_token in the answer", ErrExchange)
	}
	return p.Verify(ctx, tok.IDToken, nonce)
}

type header struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
}

type rawClaims struct {
	Issuer        string          `json:"iss"`
	Subject       string          `json:"sub"`
	Audience      json.RawMessage `json:"aud"`
	Expires       *float64        `json:"exp"`
	NotBefore     *float64        `json:"nbf"`
	IssuedAt      *float64        `json:"iat"`
	Nonce         string          `json:"nonce"`
	AZP           string          `json:"azp"`
	Email         string          `json:"email"`
	EmailVerified json.RawMessage `json:"email_verified"`
	Name          string          `json:"name"`
	GivenName     string          `json:"given_name"`
	Locale        string          `json:"locale"`
}

func bad(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrToken, fmt.Sprintf(format, a...))
}

// Verify checks an ID token: signature (RS256 or ES256 against the issuer's
// JWKS), issuer, audience, expiry and nonce.
func (p *Provider) Verify(ctx context.Context, raw, nonce string) (*Claims, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil, bad("not a JWT")
	}
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, bad("bad header")
	}
	var h header
	if err := json.Unmarshal(hb, &h); err != nil {
		return nil, bad("bad header")
	}
	if h.Alg != "RS256" && h.Alg != "ES256" {
		return nil, bad("algorithm %q is not accepted", h.Alg)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, bad("bad signature encoding")
	}
	key, err := p.key(ctx, h.Kid, h.Alg)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	switch k := key.(type) {
	case *rsa.PublicKey:
		if h.Alg != "RS256" || rsa.VerifyPKCS1v15(k, crypto.SHA256, sum[:], sig) != nil {
			return nil, bad("signature does not match")
		}
	case *ecdsa.PublicKey:
		if h.Alg != "ES256" || len(sig) != 64 ||
			!ecdsa.Verify(k, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			return nil, bad("signature does not match")
		}
	default:
		return nil, bad("unusable key")
	}

	pb, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, bad("bad payload")
	}
	var c rawClaims
	if err := json.Unmarshal(pb, &c); err != nil {
		return nil, bad("bad payload")
	}
	if strings.TrimRight(c.Issuer, "/") != p.cfg.Issuer {
		return nil, bad("wrong issuer")
	}
	aud := audiences(c.Audience)
	okAud := false
	for _, a := range aud {
		if a == p.cfg.ClientID {
			okAud = true
		}
	}
	if !okAud {
		return nil, bad("token is for another client")
	}
	if len(aud) > 1 && c.AZP != p.cfg.ClientID {
		return nil, bad("authorized party mismatch")
	}
	now := p.now()
	if c.Expires == nil || !now.Before(time.Unix(int64(*c.Expires), 0).Add(leeway)) {
		return nil, bad("token expired")
	}
	if c.NotBefore != nil && now.Add(leeway).Before(time.Unix(int64(*c.NotBefore), 0)) {
		return nil, bad("token not valid yet")
	}
	if c.IssuedAt != nil && now.Add(leeway).Before(time.Unix(int64(*c.IssuedAt), 0)) {
		return nil, bad("token issued in the future")
	}
	if nonce == "" || c.Nonce != nonce {
		return nil, bad("nonce mismatch")
	}
	if c.Subject == "" || len(c.Subject) > 255 {
		return nil, bad("missing subject")
	}
	name := c.Name
	if name == "" {
		name = c.GivenName
	}
	return &Claims{Subject: c.Subject, Email: strings.TrimSpace(c.Email), EmailVerified: truthy(c.EmailVerified), Name: name, Locale: c.Locale}, nil
}

func audiences(raw json.RawMessage) []string {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return []string{one}
	}
	var many []string
	_ = json.Unmarshal(raw, &many)
	return many
}

// truthy reads email_verified, which some providers send as the string "true".
func truthy(raw json.RawMessage) bool {
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b
	}
	var s string
	return json.Unmarshal(raw, &s) == nil && s == "true"
}

// key returns the signing key for kid, refreshing the JWKS once when the key is
// unknown (the issuer rotated its keys), but not more often than refetchGap.
func (p *Provider) key(ctx context.Context, kid, alg string) (any, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	pick := func() any {
		if kid != "" {
			return p.keys[kid]
		}
		if len(p.keys) == 1 {
			for _, k := range p.keys {
				return k
			}
		}
		return nil
	}
	if p.keys != nil && p.now().Sub(p.keysAt) < cacheTTL {
		if k := pick(); k != nil {
			return k, nil
		}
	}
	if p.keys != nil && p.now().Sub(p.fetchAt) < refetchGap {
		return nil, bad("unknown signing key")
	}
	p.fetchAt = p.now()
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if err := p.getJSON(ctx, d.JWKSURI, &set); err != nil {
		return nil, fmt.Errorf("oidc jwks: %w", err)
	}
	keys := map[string]any{}
	for i, k := range set.Keys {
		if k.Use == "enc" {
			continue
		}
		pub, err := k.public()
		if err != nil {
			continue
		}
		id := k.Kid
		if id == "" {
			id = fmt.Sprintf("#%d", i)
		}
		keys[id] = pub
	}
	p.keys, p.keysAt = keys, p.now()
	if k := pick(); k != nil {
		return k, nil
	}
	return nil, bad("unknown signing key")
}

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func (k jwk) public() (any, error) {
	b64 := base64.RawURLEncoding
	switch k.Kty {
	case "RSA":
		n, err1 := b64.DecodeString(k.N)
		e, err2 := b64.DecodeString(k.E)
		if err1 != nil || err2 != nil || len(n) < 256 || len(e) == 0 || len(e) > 4 {
			return nil, errors.New("bad RSA key")
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}, nil
	case "EC":
		if k.Crv != "P-256" {
			return nil, errors.New("unsupported curve")
		}
		x, err1 := b64.DecodeString(k.X)
		y, err2 := b64.DecodeString(k.Y)
		if err1 != nil || err2 != nil {
			return nil, errors.New("bad EC key")
		}
		if len(x) > 32 || len(y) > 32 {
			return nil, errors.New("bad EC key")
		}
		// An uncompressed point: 0x04, then X and Y padded to the curve size.
		point := make([]byte, 65)
		point[0] = 4
		copy(point[33-len(x):33], x)
		copy(point[65-len(y):], y)
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
		if err != nil {
			return nil, errors.New("point is not on the curve")
		}
		return pub, nil
	}
	return nil, errors.New("unsupported key type")
}
