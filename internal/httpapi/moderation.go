package httpapi

import (
	"net/http"

	"mercury/internal/moderation"
)

// Content moderation settings of an app (an assistant, agent, text generator,
// chat flow or flow). {appID} is the app's id.

func (s *Server) registerModeration(api routeMux) {
	const m = "/api/v1/orbits/{orbitID}/apps/{appID}/moderation"
	api.HandleFunc("GET "+m, s.authed(s.getModeration))
	api.HandleFunc("PUT "+m, s.authed(s.putModeration))
	api.HandleFunc("POST "+m+"/test", s.authed(s.testModeration))
}

func (s *Server) getModeration(w http.ResponseWriter, r *http.Request) {
	set, err := s.d.Moderation.Get(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("appID"))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, set)
}

func (s *Server) putModeration(w http.ResponseWriter, r *http.Request) {
	var in moderation.Settings
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID, appID := r.PathValue("orbitID"), r.PathValue("appID")
	set, err := s.d.Moderation.Set(r.Context(), orbitID, accountID(r), appID, in)
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	// Never the key or the words themselves: what changed and how.
	s.audit(r, orbitID, "moderation.update", appID, map[string]any{"input": set.Input, "output": set.Output,
		"provider": set.Provider, "fail_closed": set.FailClosed, "keywords": len(set.Keywords), "key_set": set.HasKey})
	writeJSON(w, http.StatusOK, set)
}

func (s *Server) testModeration(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Point string `json:"point"`
		Text  string `json:"text"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	v, err := s.d.Moderation.Test(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("appID"), in.Point, in.Text)
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"flagged": v.Flagged, "reply": v.Reply, "reason": v.Reason, "error": v.Err})
}
