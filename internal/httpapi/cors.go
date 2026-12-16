package httpapi

import (
	"net/http"
	"slices"
	"strings"
)

// publicCORS lets a widget on another site call the public chat API of an app.
// The app's embed_origins decide which sites; an empty list lets any site in.
// Credentials stay off: the widget names its visitor with a header, never a
// cookie, and the sign-in header is not allowed, so members-only pages stay
// out of reach. It reports whether the request was a cross-site one the app
// allows (crossOK) and whether it is already answered (a preflight).
func (s *Server) publicCORS(w http.ResponseWriter, r *http.Request) (crossOK, handled bool) {
	origin := r.Header.Get("Origin")
	const prefix = "/api/v1/public/"
	if origin == "" || !strings.HasPrefix(r.URL.Path, prefix) || s.sameOrigin(origin, r) {
		return false, false
	}
	code, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, prefix), "/")
	if code == "" || code == "waits" {
		return false, false
	}
	preflight := r.Method == http.MethodOptions
	p, err := s.d.Launch.Resolve(r.Context(), code)
	if err != nil || (len(p.Site.EmbedOrigins) > 0 && !slices.Contains(p.Site.EmbedOrigins, strings.ToLower(origin))) {
		if preflight {
			writeError(w, http.StatusForbidden, "bad_origin", "this site may not use the page's chat")
			return false, true
		}
		return false, false
	}
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", origin)
	h.Add("Vary", "Origin")
	h.Set("Access-Control-Expose-Headers", visitorHeader+", Retry-After")
	if preflight {
		h.Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		h.Set("Access-Control-Allow-Headers", "Content-Type, "+visitorHeader)
		h.Set("Access-Control-Max-Age", "600")
		w.WriteHeader(http.StatusNoContent)
		return true, true
	}
	return true, false
}
