package httpapi

import (
	"net/http"

	"mercury/internal/flow"
)

// Environment variables of a flow and its system variables. A secret is never
// returned: it comes back masked (has_value) and is replaced by sending a new
// value; a secret sent without a value keeps the stored one.

func (s *Server) envRoutes(api routeMux) {
	const one = "/api/v1/orbits/{orbitID}/flows/{flowID}/env"
	api.HandleFunc("GET "+one, s.authed(s.getFlowEnv))
	api.HandleFunc("PUT "+one, s.authed(s.putFlowEnv))
}

func (s *Server) getFlowEnv(w http.ResponseWriter, r *http.Request) {
	info, err := s.d.Flows.Env(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"))
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) putFlowEnv(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Env []flow.EnvVar `json:"env"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID, id := r.PathValue("orbitID"), r.PathValue("flowID")
	f, err := s.d.Flows.SetEnv(r.Context(), orbitID, accountID(r), id, in.Env)
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	names := make([]string, 0, len(f.Graph.Env))
	for _, v := range f.Graph.Env {
		names = append(names, v.Name)
	}
	// Names and types only: values never reach the audit log.
	s.audit(r, orbitID, "flow.env.update", id, map[string]any{"variables": names})
	s.publishOrbit(orbitID, "flow.updated", map[string]any{"id": f.ID, "revision": f.Revision, "by": accountID(r)})
	s.collabSaved(r, f.ID, f.Revision)
	writeJSON(w, http.StatusOK, flow.EnvInfo{Env: f.Graph.Env, System: flow.SystemVariables(), Revision: f.Revision})
}
