package httpapi

import (
	"net/http"
	"strings"

	"mercury/internal/billing"
	"mercury/internal/studio"
)

func (s *Server) registerPublish(api routeMux) {
	const a = "/api/v1/orbits/{orbitID}/assistants/{assistantID}"
	api.HandleFunc("POST "+a+"/publish", s.authed(s.publish))
	api.HandleFunc("GET "+a+"/versions", s.authed(s.listVersions))
	api.HandleFunc("POST "+a+"/versions/{versionID}/restore", s.authed(s.restoreVersion))
	api.HandleFunc("PUT "+a+"/public", s.authed(s.setPublic))
	api.HandleFunc("GET "+a+"/api-keys", s.authed(s.listAPIKeys))
	api.HandleFunc("POST "+a+"/api-keys", s.authed(s.createAPIKey))
	api.HandleFunc("DELETE "+a+"/api-keys/{keyID}", s.authed(s.deleteAPIKey))

	// The Service API: other programs, with an assistant's API key. Each call
	// names its end user, whose conversations are kept apart from everyone else's.
	const v = "/api/v1/service"
	api.HandleFunc("GET "+v+"/app", s.service(s.appInfo))
	api.HandleFunc("POST "+v+"/chat", s.service(s.appChat))
	api.HandleFunc("GET "+v+"/conversations", s.service(s.appConversations))
	api.HandleFunc("GET "+v+"/conversations/{convID}/messages", s.service(s.appMessages))
	api.HandleFunc("DELETE "+v+"/conversations/{convID}", s.service(s.appDeleteConversation))
}

func (s *Server) assistantChanged(r *http.Request, a *studio.Assistant) {
	s.publishOrbit(r.PathValue("orbitID"), "assistant.updated", map[string]string{"id": a.ID})
}

func (s *Server) publish(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Notes string `json:"notes"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &in); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
			return
		}
	}
	a, err := s.d.Studio.Publish(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), in.Notes)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	s.audit(r, r.PathValue("orbitID"), "assistant.publish", a.ID, nil)
	s.assistantChanged(r, a)
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) listVersions(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Studio.ListVersions(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) restoreVersion(w http.ResponseWriter, r *http.Request) {
	// An old version may point at libraries the member's role does not list.
	orbitID, id := r.PathValue("orbitID"), r.PathValue("assistantID")
	if old, err := s.d.Studio.VersionConfig(r.Context(), orbitID, accountID(r), id, r.PathValue("versionID")); err == nil && len(old.Knowledge.Libraries) > 0 {
		var before []string
		if cur, err := s.d.Studio.GetAssistant(r.Context(), orbitID, accountID(r), id); err == nil {
			before = cur.Config.Knowledge.Libraries
		}
		if !s.roleRefsAllowed(r, old.Knowledge.Libraries, nil, before, nil) {
			writeError(w, http.StatusForbidden, "role_forbids", "your role does not reach one of the libraries this version uses")
			return
		}
	}
	a, err := s.d.Studio.RestoreVersion(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), r.PathValue("versionID"))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	s.assistantChanged(r, a)
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) setPublic(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled bool `json:"enabled"`
		NewLink bool `json:"new_link"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	// The plan decides whether a page may be turned on; one already on may be
	// kept and have its link rotated, also after a downgrade.
	wasOn := false
	if cur, err := s.d.Studio.GetAssistant(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID")); err == nil {
		wasOn = cur.Public.Enabled
	}
	if in.Enabled && !wasOn && !s.planGate(w, r, r.PathValue("orbitID"), billing.LimitPublicPages, 1) {
		return
	}
	a, err := s.d.Studio.SetPublicLink(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), in.Enabled, in.NewLink)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	action := "app.unpublish"
	if in.Enabled {
		action = "app.publish"
	}
	s.audit(r, r.PathValue("orbitID"), action, a.ID, map[string]any{"new_link": in.NewLink})
	s.assistantChanged(r, a)
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) listAPIKeys(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Studio.ListAPIKeys(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) createAPIKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if !s.planGate(w, r, r.PathValue("orbitID"), billing.LimitAPIKeys, 1) {
		return
	}
	k, secret, err := s.d.Studio.CreateAPIKey(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), in.Name)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	s.audit(r, r.PathValue("orbitID"), "apikey.create", k.ID, map[string]any{"assistant": r.PathValue("assistantID"), "name": k.Name})
	writeJSON(w, http.StatusCreated, map[string]any{"key": k, "secret": secret})
}

func (s *Server) deleteAPIKey(w http.ResponseWriter, r *http.Request) {
	err := s.d.Studio.DeleteAPIKey(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), r.PathValue("keyID"))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	s.audit(r, r.PathValue("orbitID"), "apikey.revoke", r.PathValue("keyID"), map[string]any{"assistant": r.PathValue("assistantID")})
	w.WriteHeader(http.StatusNoContent)
}

// End-user endpoints, shared by the public page and the Service API.

type appHandler func(w http.ResponseWriter, r *http.Request, v studio.Visitor)

const visitorCookie = "mercury_visitor"

// service authenticates a Service API call by its key; the end user is the
// "user" query parameter or body field.
func (s *Server) service(h appHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || !strings.HasPrefix(secret, "mk-") {
			writeError(w, http.StatusUnauthorized, "invalid_api_key", "send the assistant's API key as Authorization: Bearer mk-...")
			return
		}
		if !s.keyAllowed(s.keyLimit, r, "key:", secret) {
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many requests for this key, try again in a minute")
			return
		}
		h(w, r, studio.APIVisitor(secret, r.URL.Query().Get("user")))
	}
}

func (s *Server) appInfo(w http.ResponseWriter, r *http.Request, v studio.Visitor) {
	app, err := s.d.Studio.AppInfo(r.Context(), v)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, app)
}

func (s *Server) appChat(w http.ResponseWriter, r *http.Request, v studio.Visitor) {
	var in struct {
		chatRequest
		User   string `json:"user"`
		Stream *bool  `json:"stream"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && r.PathValue("code") == "" && in.User != "" {
		v = studio.APIVisitor(secret, in.User)
	}
	run := func(onStart func(string, string) error, onDelta func(string) error, onStep func(studio.Step) error) (*studio.ChatResult, error) {
		turn := in.input()
		turn.OnStep = onStep
		return s.d.Studio.AppChat(r.Context(), v, turn, onStart, onDelta)
	}
	if in.Stream == nil || *in.Stream {
		s.streamChat(w, r, run)
		return
	}
	// Blocking mode: one JSON answer once the model has finished.
	res, err := run(func(string, string) error { return nil }, func(string) error { return nil }, nil)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, chatPayload(r, res))
}

func (s *Server) appConversations(w http.ResponseWriter, r *http.Request, v studio.Visitor) {
	list, err := s.d.Studio.AppConversations(r.Context(), v)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) appMessages(w http.ResponseWriter, r *http.Request, v studio.Visitor) {
	list, err := s.d.Studio.AppMessages(r.Context(), v, r.PathValue("convID"))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) appDeleteConversation(w http.ResponseWriter, r *http.Request, v studio.Visitor) {
	if err := s.d.Studio.AppDeleteConversation(r.Context(), v, r.PathValue("convID")); err != nil {
		s.studioError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
