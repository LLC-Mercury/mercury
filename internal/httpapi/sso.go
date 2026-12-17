package httpapi

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"mercury/internal/identity"
	"mercury/internal/oidc"
)

// SSOSettings turns on single sign-on through one OpenID Connect issuer.
type SSOSettings struct {
	Provider *oidc.Provider
	// Name labels the sign-in button.
	Name string
	// AllowedDomains limits SSO to these email domains; empty allows all.
	AllowedDomains []string
	// PasswordOff hides and refuses password sign-in and registration.
	PasswordOff bool
}

const (
	ssoCookie = "mercury_sso"
	ssoPath   = "/api/v1/auth/sso"
	ssoTTL    = 10 * time.Minute
)

// ssoFlow is what survives the trip to the identity provider and back. It
// travels in a signed cookie, so the callback can tell that this browser
// started the sign-in (state), and replay the nonce and PKCE verifier.
type ssoFlow struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Next     string `json:"u"`
	Expires  int64  `json:"x"`
}

var ssoNext = regexp.MustCompile(`^/(invite|c)/[A-Za-z0-9_-]{1,200}$`)

func (s *Server) registerSSO(api routeMux) {
	if s.d.SSO == nil {
		return
	}
	s.ssoLimit = newRateLimiter(120, time.Minute, 40)
	api.HandleFunc("GET "+ssoPath+"/start", s.ssoLimited(s.ssoStart))
	api.HandleFunc("GET "+ssoPath+"/callback", s.ssoLimited(s.ssoCallback))
}

// ssoLimited rate-limits by IP. There is no password to guess here, so the
// bucket is wide; it only stops floods of discovery and token requests.
func (s *Server) ssoLimited(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.ssoLimit.allow(s.clientIP(r)) {
			w.Header().Set("Retry-After", "60")
			ssoFail(w, r, "unavailable")
			return
		}
		h(w, r)
	}
}

// ssoMeta adds the sign-in options to the public /meta answer.
func (s *Server) ssoMeta(m map[string]any) map[string]any {
	m["password_login"] = s.d.SSO == nil || !s.d.SSO.PasswordOff
	if s.d.SSO != nil {
		m["sso"] = map[string]string{"name": s.d.SSO.Name, "url": ssoPath + "/start"}
	}
	return m
}

// passwordRoute refuses password sign-in and registration when SSO replaces them.
func (s *Server) passwordRoute(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.d.SSO != nil && s.d.SSO.PasswordOff {
			writeError(w, http.StatusForbidden, "password_login_disabled", "sign in with single sign-on")
			return
		}
		h(w, r)
	}
}

func randomString(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *Server) ssoKey() []byte { return s.d.Identity.DeriveKey("sso-flow-v1") }

func (s *Server) signFlow(f ssoFlow) string {
	body, _ := json.Marshal(f)
	p := base64.RawURLEncoding.EncodeToString(body)
	mac := hmac.New(sha256.New, s.ssoKey())
	mac.Write([]byte(p))
	return p + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) readFlow(v string) (ssoFlow, bool) {
	var f ssoFlow
	p, sig, ok := strings.Cut(v, ".")
	if !ok {
		return f, false
	}
	mac := hmac.New(sha256.New, s.ssoKey())
	mac.Write([]byte(p))
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || subtle.ConstantTimeCompare(got, mac.Sum(nil)) != 1 {
		return f, false
	}
	body, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil || json.Unmarshal(body, &f) != nil || time.Now().Unix() > f.Expires {
		return f, false
	}
	return f, true
}

func (s *Server) setFlowCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: ssoCookie, Value: value, Path: ssoPath, MaxAge: maxAge, //nolint:gosec // Secure follows the deployment's TLS setting (plain HTTP only for local development)
		HttpOnly: true, Secure: s.d.Secure, SameSite: http.SameSiteLaxMode}) // Lax: the callback is a cross-site redirect
}

func ssoFail(w http.ResponseWriter, r *http.Request, code string) {
	http.Redirect(w, r, "/?sso_error="+url.QueryEscape(code), http.StatusSeeOther)
}

func (s *Server) ssoStart(w http.ResponseWriter, r *http.Request) {
	next := "/"
	if n := r.URL.Query().Get("next"); ssoNext.MatchString(n) {
		next = n
	}
	verifier, challenge := oidc.PKCE(randomString)
	f := ssoFlow{State: randomString(24), Nonce: randomString(24), Verifier: verifier, Next: next, Expires: time.Now().Add(ssoTTL).Unix()}
	to, err := s.d.SSO.Provider.AuthURL(r.Context(), f.State, f.Nonce, challenge)
	if err != nil {
		s.d.Log.Warn("sso: provider unavailable", "err", err)
		ssoFail(w, r, "unavailable")
		return
	}
	s.setFlowCookie(w, s.signFlow(f), int(ssoTTL.Seconds()))
	http.Redirect(w, r, to, http.StatusFound)
}

func (s *Server) ssoCallback(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(ssoCookie)
	s.setFlowCookie(w, "", -1) // one try per cookie, whatever happens
	if err != nil {
		ssoFail(w, r, "state")
		return
	}
	f, ok := s.readFlow(c.Value)
	q := r.URL.Query()
	if !ok || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(f.State)) != 1 {
		ssoFail(w, r, "state")
		return
	}
	if q.Get("error") != "" {
		ssoFail(w, r, "denied")
		return
	}
	code := q.Get("code")
	if code == "" || len(code) > 2048 {
		ssoFail(w, r, "failed")
		return
	}
	sso := s.d.SSO
	claims, err := sso.Provider.Exchange(r.Context(), code, f.Verifier, f.Nonce)
	if err != nil {
		s.d.Log.Warn("sso: sign-in refused", "err", err)
		ssoFail(w, r, "failed")
		return
	}
	if claims.Email == "" {
		ssoFail(w, r, "no_email")
		return
	}
	if !claims.EmailVerified {
		ssoFail(w, r, "unverified_email")
		return
	}
	sess, err := s.d.Identity.LoginSSO(r.Context(), identity.SSOProfile{
		Issuer: sso.Provider.Issuer(), Subject: claims.Subject, Email: claims.Email, Name: claims.Name, Locale: claims.Locale,
	}, identity.SSOPolicy{AllowSignup: s.d.AllowSignup, AllowedDomains: sso.AllowedDomains}, s.meta2client(r))
	if err != nil {
		var ve *identity.ValidationError
		switch {
		case errors.Is(err, identity.ErrSSODomain):
			ssoFail(w, r, "domain")
		case errors.Is(err, identity.ErrSSOSignupClosed):
			ssoFail(w, r, "signup_closed")
		case errors.Is(err, identity.ErrAccountDisabled):
			ssoFail(w, r, "disabled")
		case errors.As(err, &ve):
			ssoFail(w, r, "no_email")
		default:
			s.d.Log.Error("sso: login failed", "err", err)
			ssoFail(w, r, "failed")
		}
		return
	}
	s.setSessionCookies(w, sess)
	http.Redirect(w, r, f.Next, http.StatusSeeOther)
}

// setSessionCookies sets the same cookies as a password login; the console
// then picks the session up with its usual refresh call.
func (s *Server) setSessionCookies(w http.ResponseWriter, sess *identity.Session) {
	csrf := make([]byte, 24)
	rand.Read(csrf)
	//nolint:gosec // Secure follows the deployment's TLS setting (plain HTTP only for local development)
	http.SetCookie(w, &http.Cookie{
		Name: refreshCookie, Value: sess.RefreshToken, Path: authPath,
		Expires: sess.RefreshExpiresAt, HttpOnly: true, Secure: s.d.Secure, SameSite: http.SameSiteStrictMode,
	})
	//nolint:gosec // Secure follows the deployment's TLS setting (plain HTTP only for local development); HttpOnly stays off: the console reads this CSRF cookie to echo it in a header
	http.SetCookie(w, &http.Cookie{
		Name: csrfCookie, Value: base64.RawURLEncoding.EncodeToString(csrf), Path: "/",
		Expires: sess.RefreshExpiresAt, Secure: s.d.Secure, SameSite: http.SameSiteStrictMode,
	})
}
