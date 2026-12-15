package httpapi

import "net/http"

func (s *Server) registerSpend(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/orbits/{orbitID}/usage", s.authed(s.getUsage))
	api.HandleFunc("PUT /api/v1/orbits/{orbitID}/budget", s.authed(s.setBudget))
	api.HandleFunc("GET /api/v1/orbits/{orbitID}/prices", s.authed(s.listPrices))
	api.HandleFunc("PUT /api/v1/orbits/{orbitID}/prices", s.authed(s.setPrice))
}

func (s *Server) getUsage(w http.ResponseWriter, r *http.Request) {
	u, err := s.d.Studio.GetUsage(r.Context(), r.PathValue("orbitID"), accountID(r), r.URL.Query().Get("month"))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

func (s *Server) setBudget(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Limit float64 `json:"limit"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	if err := s.d.Studio.SetBudget(r.Context(), orbitID, accountID(r), in.Limit); err != nil {
		s.studioError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "budget.updated", map[string]float64{"limit": in.Limit})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listPrices(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Studio.ListPrices(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) setPrice(w http.ResponseWriter, r *http.Request) {
	var in struct {
		CredentialID string   `json:"credential_id"`
		Model        string   `json:"model"`
		Input        *float64 `json:"input"`
		Output       *float64 `json:"output"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if err := s.d.Studio.SetPrice(r.Context(), r.PathValue("orbitID"), accountID(r), in.CredentialID, in.Model, in.Input, in.Output); err != nil {
		s.studioError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
