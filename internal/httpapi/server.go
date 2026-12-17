// Package httpapi is Mercury's HTTP layer: the JSON API under /api/v1, SSE,
// health and metrics endpoints, and the embedded console SPA for everything else.
package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"mercury/internal/apptag"
	"mercury/internal/billing"
	"mercury/internal/blob"
	"mercury/internal/blueprint"
	"mercury/internal/branding"
	"mercury/internal/collab"
	"mercury/internal/connector"
	"mercury/internal/events"
	"mercury/internal/filescan"
	"mercury/internal/flow"
	"mercury/internal/identity"
	"mercury/internal/launch"
	"mercury/internal/library"
	"mercury/internal/logarchive"
	"mercury/internal/marketplace"
	"mercury/internal/metrics"
	"mercury/internal/moderation"
	"mercury/internal/netpolicy"
	"mercury/internal/notify"
	"mercury/internal/onboarding"
	"mercury/internal/pyruntime"
	"mercury/internal/store"
	"mercury/internal/studio"
	"mercury/internal/trigger"
)

// Deps are the services the HTTP layer needs.
type Deps struct {
	Log      *slog.Logger
	DB       *store.DB
	Identity *identity.Service
	Studio   *studio.Service
	Library  *library.Service
	// Connectors give assistants tools; nil turns the endpoints off.
	Connectors *connector.Service
	// Flows run flows; nil turns the endpoints off.
	Flows *flow.Service
	// Triggers start flows on a schedule or by webhook; nil turns them off.
	Triggers *trigger.Service
	// Billing keeps plans and limits; nil leaves everything unlimited and
	// turns the operator and plan endpoints off.
	Billing *billing.Service
	// Launch keeps app pages, feedback, ready answers and usage reports.
	Launch *launch.Service
	// Catalog keeps the templates people publish; built on DB when nil.
	Catalog *blueprint.Catalog
	// Market is the marketplace catalog; built from MarketIndexes when nil.
	Market *marketplace.Service
	// MarketIndexes are the extra marketplace indexes the operator configured.
	MarketIndexes []string
	// Notify sends email and Telegram messages; nil turns the endpoints off.
	Notify *notify.Service
	// SSO turns on sign-in through an OpenID Connect issuer; nil keeps passwords only.
	SSO *SSOSettings
	// IPPolicy keeps the IP allowlists of access points; built on DB when nil.
	IPPolicy *netpolicy.Service
	// FileScan checks every uploaded file; built on DB (built-in checks only, no antivirus) when nil.
	FileScan *filescan.Service
	// Branding keeps the orbit's logo, name and colour; built on DB (and Storage) when nil.
	Branding *branding.Service
	// LogArchive moves old logs to archive files; built on DB (and Storage) when nil.
	LogArchive *logarchive.Service
	// Onboarding keeps the "Get started" checklist state; built on DB when nil.
	Onboarding *onboarding.Service
	// Tags keeps the labels of apps; built on DB when nil.
	Tags *apptag.Service
	// Moderation keeps the content moderation settings of apps; nil turns the endpoints off.
	Moderation *moderation.Service
	// MaxUpload is the largest document upload in bytes.
	MaxUpload int64
	Bus       *events.Bus
	// Storage is the file backend, reported by /readyz; nil leaves it out.
	Storage blob.Store
	// Mode is this process's mode (all, api or worker), reported by /readyz.
	Mode         string
	Metrics      *metrics.Registry
	SPA          http.Handler
	Version      string
	PublicURL    string
	AllowSignup  bool
	TrustProxy   bool
	Secure       bool // Secure flag on cookies (public URL is https)
	MetricsToken string
	// VisitorKey derives the per-app names of anonymous visitors (a key of its
	// own, made from the master key). Empty means a random key for this run.
	VisitorKey []byte
	// PythonEnabled tells the console a Python sidecar is configured (the
	// Python step then runs there and the built-in Python is not used).
	PythonEnabled bool
	// Python is the built-in managed Python; nil leaves its operator routes out.
	Python *pyruntime.Manager
	// EmbedJS is the built website widget (Preact), with precompressed copies
	// under "gzip" and "br". Empty means the small built-in iframe widget.
	EmbedJS map[string][]byte
}

// Server holds handler state.
type Server struct {
	d            Deps
	authLimit    *rateLimiter
	refreshLimit *rateLimiter
	appLimit     *rateLimiter // public chat messages per IP
	keyLimit     *rateLimiter // Service API calls per key
	newKeyLimit  *rateLimiter // keys never seen before, per IP
	publicHost   string
	visitorKey   []byte

	resetIPLimit    *rateLimiter  // password reset requests per IP
	resetMailLimit  *rateLimiter  // password reset requests per email address
	resetTokenLimit *rateLimiter  // checks and uses of a reset link, per IP (apart from sign-in attempts)
	inviteMailLimit *rateLimiter  // invitation emails per recipient in an orbit (sends and resends)
	orbitMailLimit  *rateLimiter  // invitation emails per orbit
	mailSem         chan struct{} // bounds the account emails being sent in the background
	mailWG          sync.WaitGroup

	notifyLimit *rateLimiter // test sends and Telegram lookups per orbit
	collab      *collab.Hub
	collabLimit *rateLimiter // canvas collab messages per session
	ssoLimit    *rateLimiter // single sign-on steps per IP; looser than passwords, since a company shares one address

	routes *recordingMux // every API pattern, for the role overlay
	roles  roleCache     // members' custom roles, per request
}

// New builds the root handler.
func New(d Deps) http.Handler {
	_, h := build(d)
	return h
}

func build(d Deps) (*Server, http.Handler) {
	if d.Launch == nil {
		d.Launch = launch.New(d.DB, d.Identity, d.Log)
		if d.Studio != nil {
			d.Studio.SetAnnotator(d.Launch)
		}
	}
	if d.Tags == nil && d.DB != nil {
		d.Tags = apptag.New(d.DB, d.Identity)
	}
	if d.Catalog == nil && d.DB != nil {
		d.Catalog = blueprint.NewCatalog(d.DB)
	}
	if d.Market == nil && d.DB != nil {
		d.Market = newMarket(d)
	}
	if d.IPPolicy == nil && d.DB != nil && d.Identity != nil {
		d.IPPolicy = netpolicy.New(d.DB, d.Identity, nil)
	}
	if d.FileScan == nil && d.DB != nil && d.Identity != nil {
		d.FileScan = filescan.New(d.DB, d.Identity, filescan.Options{Log: d.Log})
		if d.Library != nil { // main sets the guard itself when it builds the service
			d.Library.SetFileGuard(FileGuard(d.FileScan, d.MaxUpload))
		}
	}
	if d.Branding == nil && d.DB != nil && d.Identity != nil {
		d.Branding = branding.New(d.DB, d.Identity, d.Storage, d.FileScan)
	}
	if d.LogArchive == nil && d.DB != nil && d.Identity != nil {
		d.LogArchive = logarchive.New(d.DB, d.Identity, d.Storage, d.Log)
	}
	if d.Onboarding == nil && d.DB != nil && d.Identity != nil {
		d.Onboarding = onboarding.New(d.DB, d.Identity)
	}
	s := &Server{d: d, authLimit: newRateLimiter(10, time.Minute, 5),
		refreshLimit: newRateLimiter(300, time.Minute, 60),
		appLimit:     newRateLimiter(20, time.Minute, 10), keyLimit: newRateLimiter(600, time.Minute, 120),
		newKeyLimit: newRateLimiter(120, time.Minute, 60),
		collab:      collab.NewHub(d.Bus, collab.Options{}), collabLimit: newRateLimiter(6000, time.Minute, 200)}
	s.resetIPLimit = newRateLimiter(10, time.Hour, 5)
	s.resetMailLimit = newRateLimiter(3, time.Hour, 3)
	s.resetTokenLimit = newRateLimiter(30, time.Minute, 10)
	s.inviteMailLimit = newRateLimiter(6, time.Hour, 2)
	s.orbitMailLimit = newRateLimiter(60, time.Hour, 20)
	s.mailSem = make(chan struct{}, 8)
	s.visitorKey = d.VisitorKey
	if len(s.visitorKey) == 0 {
		s.visitorKey = make([]byte, 32)
		_, _ = rand.Read(s.visitorKey)
	}
	if u, err := url.Parse(d.PublicURL); err == nil {
		s.publicHost = u.Host
	}

	apiMux := http.NewServeMux()
	api := &recordingMux{ServeMux: apiMux}
	s.routes = api
	api.HandleFunc("GET /api/v1/meta", s.meta)
	api.HandleFunc("POST /api/v1/auth/register", s.passwordRoute(s.limited(s.register)))
	api.HandleFunc("POST /api/v1/auth/login", s.passwordRoute(s.limited(s.login)))
	api.HandleFunc("POST /api/v1/auth/password/forgot", s.passwordRoute(s.forgotPassword))
	api.HandleFunc("POST /api/v1/auth/password/reset/check", s.passwordRoute(s.limitedBy(&s.resetTokenLimit, s.checkReset)))
	api.HandleFunc("POST /api/v1/auth/password/reset", s.passwordRoute(s.limitedBy(&s.resetTokenLimit, s.resetPassword)))
	api.HandleFunc("POST /api/v1/auth/refresh", s.limitedBy(&s.refreshLimit, s.refresh))
	api.HandleFunc("POST /api/v1/auth/logout", s.logout)
	api.HandleFunc("GET /api/v1/me", s.authed(s.me))
	api.HandleFunc("POST /api/v1/me/password", s.limited(s.authed(s.changePassword)))
	api.HandleFunc("GET /api/v1/me/sessions", s.authed(s.listSessions))
	api.HandleFunc("DELETE /api/v1/me/sessions", s.authed(s.revokeOtherSessions))
	api.HandleFunc("DELETE /api/v1/me/sessions/{id}", s.authed(s.revokeSession))
	api.HandleFunc("GET /api/v1/orbits", s.authed(s.listOrbits))
	api.HandleFunc("POST /api/v1/orbits", s.authed(s.createOrbit))
	api.HandleFunc("GET /api/v1/orbits/{orbitID}", s.authed(s.getOrbit))
	api.HandleFunc("PATCH /api/v1/orbits/{orbitID}", s.authed(s.renameOrbit))
	api.HandleFunc("DELETE /api/v1/orbits/{orbitID}", s.authed(s.deleteOrbit))
	api.HandleFunc("POST /api/v1/orbits/{orbitID}/owner", s.authed(s.transferOwner))
	api.HandleFunc("GET /api/v1/orbits/{orbitID}/members", s.authed(s.listMembers))
	api.HandleFunc("GET /api/v1/orbits/{orbitID}/events", s.authed(s.orbitEvents))
	api.HandleFunc("PATCH /api/v1/orbits/{orbitID}/members/{accountID}", s.authed(s.changeRole))
	api.HandleFunc("DELETE /api/v1/orbits/{orbitID}/members/{accountID}", s.authed(s.removeMember))
	api.HandleFunc("GET /api/v1/orbits/{orbitID}/invites", s.authed(s.listInvites))
	api.HandleFunc("POST /api/v1/orbits/{orbitID}/invites", s.authed(s.createInvite))
	api.HandleFunc("DELETE /api/v1/orbits/{orbitID}/invites/{inviteID}", s.authed(s.revokeInvite))
	api.HandleFunc("POST /api/v1/orbits/{orbitID}/invites/{inviteID}/resend", s.authed(s.resendInvite))
	api.HandleFunc("GET /api/v1/invites/{token}", s.limited(s.previewInvite))
	api.HandleFunc("POST /api/v1/invites/{token}/accept", s.limited(s.authed(s.acceptInvite)))
	s.registerSSO(api)
	s.registerRoles(api)
	s.registerAudit(api)
	if d.IPPolicy != nil {
		s.registerIPPolicies(api)
	}
	if d.FileScan != nil {
		s.registerFileScan(api)
	}
	if d.Branding != nil {
		s.registerBranding(api)
	}
	if d.LogArchive != nil {
		s.registerLogArchive(api)
	}
	if d.Onboarding != nil {
		s.registerOnboarding(api)
	}
	s.registerBilling(api)
	if d.Python != nil {
		s.registerPython(api)
	}
	s.registerStudio(api)
	if d.Tags != nil {
		s.tagRoutes(api)
	}
	s.registerLibrary(api)
	s.registerLibrarySources(api)
	s.registerLibraryKnowledge(api)
	s.registerKnowledgeAPI(api)
	s.registerConnectors(api)
	s.registerMarketplace(api)
	s.registerLaunch(api)
	s.registerNotify(api)
	if d.Flows != nil {
		s.flowRoutes(api)
		s.snippetRoutes(api)
		s.collabRoutes(api)
		s.waitRoutes(api)
		s.envRoutes(api)
	}
	if d.Moderation != nil {
		s.registerModeration(api)
	}
	if d.Triggers != nil {
		s.triggerRoutes(api)
	}
	api.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})

	root := http.NewServeMux()
	root.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	root.HandleFunc("GET /readyz", s.ready)
	root.HandleFunc("GET /metrics", s.metrics)
	root.HandleFunc("GET /embed.js", s.embedScript)
	s.registerMCP(root)
	s.registerPluginPublic(root)
	if d.Flows != nil {
		s.publicWaitRoutes(root)
	}
	root.Handle("/api/", s.apiGuard(s.roleGuard(apiMux)))
	root.Handle("/", d.SPA)

	return s, s.recoverer(s.accessLog(securityHeaders(s.ipGuard(root))))
}

// ready answers load balancers and orchestrators: 200 when this process can
// do its work, 503 when the database, the file storage or the shared event
// transport is down. The body says which, without addresses or messages.
func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	type part struct {
		Backend string `json:"backend,omitempty"`
		Status  string `json:"status"`
	}
	res := struct {
		Status   string `json:"status"`
		Mode     string `json:"mode,omitempty"`
		Database part   `json:"database"`
		Storage  *part  `json:"storage,omitempty"`
		Events   part   `json:"events"`
	}{Status: "ready", Mode: s.d.Mode, Database: part{Backend: string(s.d.DB.Dialect), Status: "ok"}}
	down := func(p *part, what string, err error) {
		p.Status = "unavailable"
		res.Status = "unavailable"
		s.d.Log.Warn("readyz: "+what+" unavailable", "err", err)
	}
	if err := s.d.DB.R.PingContext(ctx); err != nil {
		down(&res.Database, "database", err)
	}
	if s.d.Storage != nil {
		res.Storage = &part{Backend: s.d.Storage.Kind(), Status: "ok"}
		if err := s.d.Storage.Ping(ctx); err != nil {
			down(res.Storage, "storage", err)
		}
	}
	res.Events = part{Backend: s.d.Bus.Transport(), Status: "ok"}
	if err := s.d.Bus.Health(); err != nil {
		down(&res.Events, "events", err)
	}
	code := http.StatusOK
	if res.Status != "ready" {
		code = http.StatusServiceUnavailable
	}
	writeJSON(w, code, res)
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	if tok := s.d.MetricsToken; tok != "" {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(tok)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	s.d.Metrics.Write(w)
}

func (s *Server) meta(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.ssoMeta(map[string]any{"name": "Mercury", "version": s.d.Version, "allow_signup": s.d.AllowSignup, "max_upload_mb": s.d.MaxUpload >> 20, "python": s.d.PythonEnabled || (s.d.Python != nil && s.d.Python.Ready()), "password_reset": s.passwordResetOn(), "email": s.d.Notify.EmailConfigured()}))
}

// apiGuard applies API-wide rules: no caching, small JSON bodies, and CSRF checks
// for state-changing requests: a body must be JSON (HTML forms cannot send that
// cross-site) and the Origin header, when present, must be ours. Authenticated
// endpoints also need the Bearer header, which a foreign site cannot attach.
func (s *Server) apiGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		// A widget on another site may call the public chat API, if the app
		// lets that site in. Everything else stays same-origin.
		crossOK, handled := s.publicCORS(w, r)
		if handled {
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			ct := r.Header.Get("Content-Type")
			upload := (isUpload(r) || isPluginUpload(r) || isAgentUpload(r) || isBrandingUpload(r) || isKnowledgeUpload(r)) && strings.HasPrefix(ct, "multipart/form-data")
			recording := isRecording(r) && strings.HasPrefix(ct, "audio/")
			// The Service API takes a batch CSV as a plain CSV body or a form; it needs the Bearer header like everything there.
			csvBody := isServiceBatchUpload(r) && (strings.HasPrefix(ct, "text/csv") || strings.HasPrefix(ct, "multipart/form-data"))
			if r.ContentLength != 0 && !upload && !recording && !csvBody && !strings.HasPrefix(ct, "application/json") {
				writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "use application/json")
				return
			}
			if origin := r.Header.Get("Origin"); origin != "" && !crossOK && !s.sameOrigin(origin, r) {
				writeError(w, http.StatusForbidden, "bad_origin", "cross-origin request rejected")
				return
			}
			limit := int64(1 << 20)
			if recording {
				limit = maxRecording + 1<<10
			}
			if strings.Contains(r.URL.Path, "/flows") {
				limit = 2 << 20 // a flow graph may be up to 1 MB, plus run inputs
			}
			if upload {
				limit += s.d.MaxUpload
			}
			if isPluginUpload(r) {
				limit = pluginUploadLimit
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) sameOrigin(origin string, r *http.Request) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return u.Host == r.Host || (s.publicHost != "" && u.Host == s.publicHost)
}

type ctxKey int

const accountKey ctxKey = 1

// authed requires a valid Bearer access token.
func (s *Server) authed(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" {
			writeError(w, http.StatusUnauthorized, "unauthorized", "missing access token")
			return
		}
		id, session, err := s.d.Identity.CheckAccess(r.Context(), token)
		switch {
		case errors.Is(err, identity.ErrSessionRevoked):
			writeError(w, http.StatusUnauthorized, "session_revoked", "this session was ended; sign in again")
			return
		case errors.Is(err, identity.ErrAccountDisabled):
			writeError(w, http.StatusUnauthorized, "account_disabled", "this account is disabled")
			return
		case errors.Is(err, identity.ErrInvalidToken):
			writeError(w, http.StatusUnauthorized, "unauthorized", "invalid or expired access token")
			return
		case err != nil:
			s.d.Log.Error("session check failed", "err", err)
			writeError(w, http.StatusInternalServerError, "internal", "internal error")
			return
		}
		ctx := context.WithValue(r.Context(), accountKey, id)
		ctx = connector.WithConsole(ctx) // a signed-in person: the only caller debug plugins run for
		h(w, r.WithContext(context.WithValue(ctx, sessionKey, session)))
	}
}

// stillAuthed re-checks the caller's session; long-lived streams call it on
// their heartbeat and close when it ends (logout, "sign out this device", a
// password change, a disabled account). A database error keeps the stream.
func (s *Server) stillAuthed(r *http.Request) bool {
	err := s.d.Identity.SessionLive(r.Context(), accountID(r), sessionID(r))
	return !errors.Is(err, identity.ErrSessionRevoked) && !errors.Is(err, identity.ErrAccountDisabled)
}

func accountID(r *http.Request) string {
	id, _ := r.Context().Value(accountKey).(string)
	return id
}

// limited applies the per-IP rate limit for authentication endpoints.
func (s *Server) limited(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.authLimit.allow(s.clientIP(r)) {
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many attempts, try again later")
			return
		}
		h(w, r)
	}
}

// limitedBy is limited with its own limiter, for endpoints that already
// need a valid secret (the refresh token) and are hit on every page load.
func (s *Server) limitedBy(l **rateLimiter, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !(*l).allow(s.clientIP(r)) {
			w.Header().Set("Retry-After", "10")
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many attempts, try again later")
			return
		}
		h(w, r)
	}
}

func (s *Server) clientIP(r *http.Request) string {
	if s.d.TrustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), geolocation=(), microphone=(self)")
		// Public app pages may sit in a frame on any site (the embed widget);
		// everything else, the console above all, never may.
		ancestors := "'none'"
		if framable(r.URL.Path) {
			ancestors = "*"
		} else {
			h.Set("X-Frame-Options", "DENY")
		}
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; media-src 'self' blob:; font-src 'self' data:; connect-src 'self'; frame-ancestors "+ancestors+"; base-uri 'self'; form-action 'self'")
		next.ServeHTTP(w, r)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Flush keeps SSE streaming working through the wrapper.
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		if sw.status == 0 {
			sw.status = http.StatusOK
		}
		d := time.Since(start)
		s.d.Metrics.ObserveHTTP(r.Method, sw.status, d)
		if r.URL.Path == "/healthz" || r.URL.Path == "/metrics" {
			return
		}
		level := slog.LevelDebug
		if strings.HasPrefix(r.URL.Path, "/api/") {
			level = slog.LevelInfo
		}
		if sw.status >= 500 {
			level = slog.LevelError
		}
		s.d.Log.Log(r.Context(), level, "http", "method", r.Method, "path", redactPath(r.URL.Path), "status", sw.status, "ms", d.Milliseconds())
	})
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if e, ok := v.(error); ok && errors.Is(e, http.ErrAbortHandler) {
					panic(v)
				}
				s.d.Log.Error("panic in handler", "panic", v, "path", redactPath(r.URL.Path))
				writeError(w, http.StatusInternalServerError, "internal", "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// redactPath hides secrets carried in URLs (invite, webhook and wait tokens) from the access log.
func redactPath(p string) string {
	for _, prefix := range []string{"/api/v1/invites/", "/invite/", "/api/v1/hooks/", "/api/v1/public/waits/", "/api/v1/public/", "/c/", "/w/", "/x/"} {
		if rest, ok := strings.CutPrefix(p, prefix); ok && rest != "" {
			suffix := ""
			if i := strings.IndexByte(rest, '/'); i >= 0 {
				suffix = rest[i:]
			}
			return prefix + "[redacted]" + suffix
		}
	}
	return p
}
