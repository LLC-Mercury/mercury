package httpapi

import (
	"errors"
	"net/http"

	"mercury/internal/branding"
	"mercury/internal/flow"
	"mercury/internal/identity"
)

// Waits: runs that wait for a person. The person answers through a link
// (/w/<token> in the console, the public endpoints here) or, as a member of
// the orbit, from the console.

// publicWaitRoutes go on the root mux: "/api/v1/public/waits/{token}" would
// overlap the public app pages' "/api/v1/public/{code}/…" routes on the API
// mux, which Go's ServeMux refuses. The root mux picks them over "/api/" as
// the more specific patterns; apiGuard still applies.
func (s *Server) publicWaitRoutes(root *http.ServeMux) {
	const p = "/api/v1/public/waits/{token}"
	root.Handle("GET "+p, s.apiGuard(http.HandlerFunc(s.publicWait)))
	root.Handle("POST "+p, s.apiGuard(http.HandlerFunc(s.answerWait)))
}

func (s *Server) waitRoutes(api routeMux) {
	const one = "/api/v1/orbits/{orbitID}/flows/{flowID}"
	api.HandleFunc("GET "+one+"/waits", s.authed(s.listWaits))
	api.HandleFunc("POST "+one+"/waits/{waitID}/respond", s.authed(s.respondWait))
}

type waitAnswer struct {
	Values map[string]any `json:"values"`
}

// waitError writes errors of the wait endpoints. The path is redacted when
// logged: it carries the token.
func (s *Server) waitError(w http.ResponseWriter, r *http.Request, err error) {
	var ve *identity.ValidationError
	switch {
	case errors.Is(err, flow.ErrWaitClosed):
		writeError(w, http.StatusConflict, "wait_closed", err.Error())
	case errors.As(err, &ve), errors.Is(err, identity.ErrNotFound), errors.Is(err, identity.ErrForbidden):
		s.identityError(w, r, err)
	default:
		s.d.Log.Error("request failed", "path", redactPath(r.URL.Path), "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
	}
}

func (s *Server) publicWait(w http.ResponseWriter, r *http.Request) {
	if s.d.Flows == nil {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	pw, err := s.d.Flows.PublicWait(r.Context(), r.PathValue("token"))
	if err != nil {
		s.waitError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, publicWaitPage{PublicWait: pw, Brand: s.brandFor(r, pw.OrbitID, branding.App{ShowLabel: true})})
}

func (s *Server) answerWait(w http.ResponseWriter, r *http.Request) {
	if s.d.Flows == nil {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	if !s.appLimit.allow("ip:" + s.clientIP(r)) {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many requests, try again in a minute")
		return
	}
	var in waitAnswer
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if err := s.d.Flows.AnswerByToken(r.Context(), r.PathValue("token"), in.Values); err != nil {
		s.waitError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "answered"})
}

func (s *Server) listWaits(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Flows.Waits(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"), r.URL.Query().Get("status"))
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) respondWait(w http.ResponseWriter, r *http.Request) {
	var in waitAnswer
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	err := s.d.Flows.Respond(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"), r.PathValue("waitID"), in.Values)
	if err != nil {
		s.waitError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "answered"})
}
