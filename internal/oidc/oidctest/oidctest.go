// Package oidctest is a fake OpenID Connect provider for tests (and for trying
// single sign-on by hand): discovery, JWKS, an authorization endpoint that
// approves at once, and a token endpoint that checks the client secret and PKCE.
package oidctest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"time"
)

// User is who signs in at the fake provider.
type User struct {
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
}

// IdP is a running fake provider.
type IdP struct {
	Server   *httptest.Server
	ClientID string
	Secret   string
	Kid      string

	mu    sync.Mutex
	User  User
	EC    bool                 // sign with ES256 instead of RS256
	Wrong bool                 // sign with a key that is not in the JWKS
	Edit  func(map[string]any) // change the claims before signing
	rsa   *rsa.PrivateKey
	ec    *ecdsa.PrivateKey
	other *rsa.PrivateKey
	codes map[string]grant
}

type grant struct {
	nonce, challenge, redirect string
	user                       User
}

// New starts a provider. Close it when done.
func New(clientID, secret string) *IdP {
	i := &IdP{ClientID: clientID, Secret: secret, Kid: "k1", codes: map[string]grant{},
		User: User{Subject: "sub-1", Email: "ann@example.com", EmailVerified: true, Name: "Ann"}}
	i.rsa, _ = rsa.GenerateKey(rand.Reader, 2048)
	i.other, _ = rsa.GenerateKey(rand.Reader, 2048)
	i.ec, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", i.discovery)
	mux.HandleFunc("/jwks", i.jwks)
	mux.HandleFunc("/authorize", i.authorize)
	mux.HandleFunc("/token", i.token)
	i.Server = httptest.NewServer(mux)
	return i
}

// URL is the issuer address.
func (i *IdP) URL() string { return i.Server.URL }

// Close stops the provider.
func (i *IdP) Close() { i.Server.Close() }

// SetUser changes who signs in next.
func (i *IdP) SetUser(u User) {
	i.mu.Lock()
	i.User = u
	i.mu.Unlock()
}

func (i *IdP) discovery(w http.ResponseWriter, r *http.Request) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"issuer": i.URL(), "authorization_endpoint": i.URL() + "/authorize",
		"token_endpoint": i.URL() + "/token", "jwks_uri": i.URL() + "/jwks",
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
	})
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func pad32(b []byte) []byte {
	out := make([]byte, 32)
	copy(out[32-len(b):], b)
	return out
}

func (i *IdP) jwks(w http.ResponseWriter, r *http.Request) {
	keys := []map[string]any{{
		"kty": "RSA", "kid": i.Kid, "use": "sig", "alg": "RS256",
		"n": b64(i.rsa.N.Bytes()), "e": b64(big.NewInt(int64(i.rsa.E)).Bytes()),
	}, {
		"kty": "EC", "kid": i.Kid + "-ec", "use": "sig", "alg": "ES256", "crv": "P-256",
		"x": b64(pad32(i.ec.X.Bytes())), "y": b64(pad32(i.ec.Y.Bytes())),
	}}
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
}

func (i *IdP) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	redirect := q.Get("redirect_uri")
	if q.Get("client_id") != i.ClientID || q.Get("response_type") != "code" || redirect == "" ||
		q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("nonce") == "" || q.Get("state") == "" {
		http.Error(w, "bad authorization request", http.StatusBadRequest)
		return
	}
	code := b64(randBytes(12))
	i.mu.Lock()
	i.codes[code] = grant{nonce: q.Get("nonce"), challenge: q.Get("code_challenge"), redirect: redirect, user: i.User}
	i.mu.Unlock()
	u, _ := url.Parse(redirect)
	v := u.Query()
	v.Set("code", code)
	v.Set("state", q.Get("state"))
	u.RawQuery = v.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound) //nolint:gosec // test double: the redirect target is the client's registered redirect URI
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func (i *IdP) token(w http.ResponseWriter, r *http.Request) {
	if r.ParseForm() != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	id, secret, basic := r.BasicAuth()
	if !basic {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	} else {
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	}
	if id != i.ClientID || secret != i.Secret {
		http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
		return
	}
	i.mu.Lock()
	g, ok := i.codes[r.PostForm.Get("code")]
	delete(i.codes, r.PostForm.Get("code")) // a code works once
	i.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if !ok || g.redirect != r.PostForm.Get("redirect_uri") || b64(sum[:]) != g.challenge {
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	}
	claims := map[string]any{
		"iss": i.URL(), "sub": g.user.Subject, "aud": i.ClientID,
		"iat": time.Now().Unix(), "exp": time.Now().Add(5 * time.Minute).Unix(), "nonce": g.nonce,
		"email": g.user.Email, "email_verified": g.user.EmailVerified, "name": g.user.Name,
	}
	i.mu.Lock()
	edit := i.Edit
	i.mu.Unlock()
	if edit != nil {
		edit(claims)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": i.Sign(claims)})
}

// Sign makes an ID token from claims, honoring EC and Wrong.
func (i *IdP) Sign(claims map[string]any) string {
	i.mu.Lock()
	ec, wrong := i.EC, i.Wrong
	i.mu.Unlock()
	hdr := map[string]any{"typ": "JWT", "alg": "RS256", "kid": i.Kid}
	if ec {
		hdr["alg"], hdr["kid"] = "ES256", i.Kid+"-ec"
	}
	hb, _ := json.Marshal(hdr)
	pb, _ := json.Marshal(claims)
	signing := b64(hb) + "." + b64(pb)
	sum := sha256.Sum256([]byte(signing))
	var sig []byte
	if ec {
		key := i.ec
		if wrong {
			key, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		}
		r, s, _ := ecdsa.Sign(rand.Reader, key, sum[:])
		sig = append(pad32(r.Bytes()), pad32(s.Bytes())...)
	} else {
		key := i.rsa
		if wrong {
			key = i.other
		}
		sig, _ = rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	}
	return signing + "." + b64(sig)
}
