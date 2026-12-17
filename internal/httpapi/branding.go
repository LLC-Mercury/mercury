package httpapi

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"mercury/internal/billing"
	"mercury/internal/blob"
	"mercury/internal/branding"
	"mercury/internal/flow"
)

// Workspace branding: the orbit's logo, name, colour and the switch that hides
// the Mercury label. The console edits it under /orbits/{id}/branding; the
// public pages get the merged result in their own answers (brand), and the
// logo and a small JSON document are served without sign-in under /api/v1/brand.

func (s *Server) registerBranding(api routeMux) {
	const o = "/api/v1/orbits/{orbitID}/branding"
	api.HandleFunc("GET "+o, s.authed(s.getBranding))
	api.HandleFunc("PUT "+o, s.authed(s.putBranding))
	api.HandleFunc("POST "+o+"/logo", s.authed(s.uploadLogo))
	api.HandleFunc("DELETE "+o+"/logo", s.authed(s.deleteLogo))
	// Public. "brand" is not under /public/ on purpose: that prefix is the
	// pages' "{code}" pattern, and the two would overlap.
	api.HandleFunc("GET /api/v1/brand/{orbitID}", s.publicBrand)
	api.HandleFunc("GET /api/v1/brand/{orbitID}/logo", s.publicLogo)
}

// isBrandingUpload is the logo upload: a multipart body like the other uploads.
func isBrandingUpload(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/orbits/") && strings.HasSuffix(r.URL.Path, "/branding/logo")
}

// canHideLabel says whether the orbit's plan lets it hide the Mercury label.
// Without a billing service (or a plan) nothing is gated.
func (s *Server) canHideLabel(r *http.Request, orbitID string) bool {
	if s.d.Billing == nil {
		return true
	}
	err := s.d.Billing.Check(r.Context(), orbitID, billing.LimitHideBranding, 1)
	if err != nil {
		var le *billing.LimitError
		if !errors.As(err, &le) {
			s.d.Log.Error("plan check failed", "err", err)
		}
		return false
	}
	return true
}

// brandFor is the brand a visitor's page shows: the orbit's brand merged with
// the app's own settings. A failure leaves the page unbranded, never broken.
func (s *Server) brandFor(r *http.Request, orbitID string, a branding.App) branding.Visible {
	if s.d.Branding == nil {
		return branding.Visible{HideLabel: !a.ShowLabel}
	}
	b, err := s.d.Branding.Public(r.Context(), orbitID)
	if err != nil {
		s.d.Log.Error("branding read failed", "err", err)
		return branding.Visible{HideLabel: !a.ShowLabel}
	}
	return branding.Resolve(orbitID, b, a, b.HideLabel && s.canHideLabel(r, orbitID))
}

type brandingView struct {
	branding.Brand
	LogoURL      string `json:"logo_url,omitempty"`
	CanHideLabel bool   `json:"can_hide_label"`
	MaxLogoKB    int    `json:"max_logo_kb"`
}

func (s *Server) brandingView(r *http.Request, orbitID string, b branding.Brand) brandingView {
	v := brandingView{Brand: b, CanHideLabel: s.canHideLabel(r, orbitID), MaxLogoKB: branding.MaxLogoBytes >> 10}
	if b.HasLogo {
		v.LogoURL = branding.LogoPath(orbitID, b)
	}
	return v
}

func (s *Server) brandingError(w http.ResponseWriter, r *http.Request, err error) {
	if s.fileScanError(w, err) {
		return
	}
	switch {
	case errors.Is(err, branding.ErrNoStorage):
		writeError(w, http.StatusServiceUnavailable, "no_storage", "file storage is not available")
	default:
		s.identityError(w, r, err)
	}
}

func (s *Server) getBranding(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	b, err := s.d.Branding.Get(r.Context(), orbitID, accountID(r))
	if err != nil {
		s.brandingError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.brandingView(r, orbitID, b))
}

func (s *Server) putBranding(w http.ResponseWriter, r *http.Request) {
	var in branding.Input
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	// Turning the label off is a plan feature; leaving it off is not checked again.
	if in.HideLabel {
		cur, err := s.d.Branding.Get(r.Context(), orbitID, accountID(r))
		if err != nil {
			s.brandingError(w, r, err)
			return
		}
		if !cur.HideLabel && !s.planGate(w, r, orbitID, billing.LimitHideBranding, 1) {
			return
		}
	}
	b, err := s.d.Branding.Save(r.Context(), orbitID, accountID(r), in)
	if err != nil {
		s.brandingError(w, r, err)
		return
	}
	s.audit(r, orbitID, "branding.update", orbitID, map[string]any{"name": b.Name, "accent_hex": b.AccentHex, "hide_label": b.HideLabel})
	writeJSON(w, http.StatusOK, s.brandingView(r, orbitID, b))
}

func (s *Server) uploadLogo(w http.ResponseWriter, r *http.Request) {
	_, data, err := formFile(r, branding.MaxLogoBytes)
	var mbe *http.MaxBytesError
	switch {
	case errors.Is(err, errBadUpload):
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	case errors.As(err, &mbe):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]apiError{"error": {Code: "validation", Message: "the logo is larger than 512 KB", Field: "file", Reason: "too_large"}})
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, "bad_request", "could not read the file")
		return
	}
	orbitID := r.PathValue("orbitID")
	b, err := s.d.Branding.SetLogo(r.Context(), orbitID, accountID(r), data)
	if err != nil {
		s.brandingError(w, r, err)
		return
	}
	s.audit(r, orbitID, "branding.logo_set", orbitID, map[string]any{"mime": b.LogoMime, "size": b.LogoSize, "sha256": b.LogoSHA})
	writeJSON(w, http.StatusOK, s.brandingView(r, orbitID, b))
}

func (s *Server) deleteLogo(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	b, err := s.d.Branding.RemoveLogo(r.Context(), orbitID, accountID(r))
	if err != nil {
		s.brandingError(w, r, err)
		return
	}
	s.audit(r, orbitID, "branding.logo_remove", orbitID, nil)
	writeJSON(w, http.StatusOK, s.brandingView(r, orbitID, b))
}

// ---- public ----

// notModified answers a conditional GET with the validator etag; true when it
// sent 304.
func notModified(w http.ResponseWriter, r *http.Request, etag string) bool {
	w.Header().Set("ETag", etag)
	for _, c := range strings.Split(r.Header.Get("If-None-Match"), ",") {
		c = strings.TrimPrefix(strings.TrimSpace(c), "W/")
		if c == etag || c == "*" {
			w.WriteHeader(http.StatusNotModified)
			return true
		}
	}
	return false
}

// publicBrand is the orbit's brand for anyone: the same data the pages get,
// without per-app overrides. It can be cached and revalidated with its ETag.
func (s *Server) publicBrand(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	b, err := s.d.Branding.Public(r.Context(), orbitID)
	if err != nil {
		s.d.Log.Error("branding read failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	hide := b.HideLabel && s.canHideLabel(r, orbitID)
	w.Header().Set("Cache-Control", "public, max-age=300, must-revalidate")
	w.Header().Set("Vary", "Accept-Encoding")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	etag := b.ETag()
	if hide != b.HideLabel { // the plan changed what is shown, so the validator must too
		etag = etag[:len(etag)-1] + `p"`
	}
	if notModified(w, r, etag) {
		return
	}
	writeJSON(w, http.StatusOK, branding.Resolve(orbitID, b, branding.App{ShowLabel: true}, hide))
}

// publicLogo serves the logo bytes. SVG is the risky one: the answer is an
// image type with nosniff, and a policy that forbids scripts, frames, forms
// and every network request, so even a file that slipped past the check
// cannot run anything when opened on its own.
func (s *Server) publicLogo(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	rc, b, err := s.d.Branding.Logo(r.Context(), orbitID)
	if err != nil {
		if errors.Is(err, blob.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "no logo")
			return
		}
		s.d.Log.Error("logo read failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	defer func() { _ = rc.Close() }()
	h := w.Header()
	if v := r.URL.Query().Get("v"); v != "" && strings.HasPrefix(b.LogoSHA, v) {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "public, max-age=300, must-revalidate")
	}
	h.Set("Content-Type", b.LogoMime)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; sandbox")
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	h.Set("Content-Disposition", `inline; filename="logo`+logoExt(b.LogoMime)+`"`)
	if notModified(w, r, `"`+b.LogoSHA+`"`) {
		return
	}
	h.Set("Content-Length", strconv.FormatInt(b.LogoSize, 10))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, rc)
}

func logoExt(mime string) string {
	switch mime {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	}
	return ".svg"
}

// publicWaitPage is the answer for a wait link: the form and the brand.
type publicWaitPage struct {
	*flow.PublicWait
	Brand branding.Visible `json:"brand"`
}
