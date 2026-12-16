package httpapi

import (
	"errors"
	"net/http"
	"time"

	"mercury/internal/library"
)

// registerLibrarySources adds the website, Notion and Google Drive sources of a library.
// Previews, syncs and new sources reach other servers: a small budget per
// orbit keeps a script from crawling through Mercury.
func (s *Server) registerLibrarySources(api *http.ServeMux) {
	if s.d.Library == nil {
		return
	}
	limit := newRateLimiter(10, time.Minute, 10)
	const base = "/api/v1/orbits/{orbitID}/libraries/{libraryID}/sources"
	const one = base + "/{sourceID}"
	api.HandleFunc("GET "+base, s.authed(s.listSources))
	api.HandleFunc("POST "+base, s.authed(s.sourceBudget(limit, s.createSource)))
	api.HandleFunc("POST "+base+"/preview", s.authed(s.sourceBudget(limit, s.previewSource)))
	api.HandleFunc("PATCH "+one, s.authed(s.updateSource))
	api.HandleFunc("DELETE "+one, s.authed(s.deleteSource))
	api.HandleFunc("POST "+one+"/sync", s.authed(s.sourceBudget(limit, s.syncSource)))
}

// sourceBudget lets editors through while the orbit has budget left.
// Others are turned away before they spend it.
func (s *Server) sourceBudget(limit *rateLimiter, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := s.d.Library.CheckSourceEditor(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), accountID(r)); err != nil {
			s.sourceError(w, r, err)
			return
		}
		if !limit.allow("sources:" + r.PathValue("orbitID")) {
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many site, Notion and Drive requests, try again in a minute")
			return
		}
		h(w, r)
	}
}

func (s *Server) sourceError(w http.ResponseWriter, r *http.Request, err error) {
	var se *library.SourceError
	if errors.As(err, &se) {
		status := http.StatusUnprocessableEntity
		switch se.Code {
		case "source_busy":
			status = http.StatusConflict
		case "sources_off":
			status = http.StatusServiceUnavailable
		case "notion_rate_limited", "gdrive_rate_limited":
			status = http.StatusTooManyRequests
		case "fetch_failed", "notion_unreachable", "notion_unavailable", "gdrive_unreachable", "gdrive_unavailable":
			status = http.StatusBadGateway
		}
		writeError(w, status, se.Code, se.Message)
		return
	}
	s.libraryError(w, r, err)
}

func (s *Server) listSources(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Library.ListSources(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), accountID(r))
	if err != nil {
		s.sourceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) createSource(w http.ResponseWriter, r *http.Request) {
	var in library.SourceInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	src, err := s.d.Library.CreateSource(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), accountID(r), in)
	if err != nil {
		s.sourceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, src)
}

func (s *Server) previewSource(w http.ResponseWriter, r *http.Request) {
	var in library.SourceInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	p, err := s.d.Library.PreviewSource(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), accountID(r), in)
	if err != nil {
		s.sourceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) updateSource(w http.ResponseWriter, r *http.Request) {
	var in library.SourceInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	src, err := s.d.Library.UpdateSource(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), r.PathValue("sourceID"), accountID(r), in)
	if err != nil {
		s.sourceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, src)
}

func (s *Server) deleteSource(w http.ResponseWriter, r *http.Request) {
	n, err := s.d.Library.DeleteSource(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), r.PathValue("sourceID"), accountID(r))
	if err != nil {
		s.sourceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"removed_documents": n})
}

func (s *Server) syncSource(w http.ResponseWriter, r *http.Request) {
	src, err := s.d.Library.SyncSource(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), r.PathValue("sourceID"), accountID(r))
	if err != nil {
		s.sourceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, src)
}
