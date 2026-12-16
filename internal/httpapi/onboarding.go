package httpapi

import (
	"net/http"
)

// The "Get started" card of the sidebar: one cheap read of the checklist and a
// per-person choice to collapse or dismiss it.

func (s *Server) registerOnboarding(api routeMux) {
	const o = "/api/v1/orbits/{orbitID}/onboarding"
	api.HandleFunc("GET "+o, s.authed(s.getOnboarding))
	api.HandleFunc("PUT "+o, s.authed(s.putOnboarding))
}

func (s *Server) getOnboarding(w http.ResponseWriter, r *http.Request) {
	c, err := s.d.Onboarding.Get(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) putOnboarding(w http.ResponseWriter, r *http.Request) {
	var in struct {
		State string `json:"state"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	if err := s.d.Onboarding.Set(r.Context(), orbitID, accountID(r), in.State); err != nil {
		s.identityError(w, r, err)
		return
	}
	c, err := s.d.Onboarding.Get(r.Context(), orbitID, accountID(r))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}
