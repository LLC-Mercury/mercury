package httpapi

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"strings"
	"time"

	"mercury/internal/studio"
)

func (s *Server) registerPublish(api *http.ServeMux) {
	const a = "/api/v1/orbits/{orbitID}/assistants/{assistantID}"
	api.HandleFunc("POST "+a+"/publish", s.authed(s.publish))
	api.HandleFunc("GET "+a+"/versions", s.authed(s.listVersions))
	api.HandleFunc("POST "+a+"/versions/{versionID}/restore", s.authed(s.restoreVersion))
	api.HandleFunc("PUT "+a+"/public", s.authed(s.setPublic))
	api.HandleFunc("GET "+a+"/api-keys", s.authed(s.listAPIKeys))
	api.HandleFunc("POST "+a+"/api-keys", s.authed(s.createAPIKey))
	api.HandleFunc("DELETE "+a+"/api-keys/{keyID}", s.authed(s.deleteAPIKey))

	// The public chat page: anyone with the link, told apart by a cookie.
	const p = "/api/v1/public/{code}"
	api.HandleFunc("GET "+p, s.public(s.appInfo))
	api.HandleFunc("POST "+p+"/chat", s.public(s.appChat))
	api.HandleFunc("GET "+p+"/conversations", s.public(s.appConversations))
	api.HandleFunc("GET "+p+"/conversations/{convID}/messages", s.public(s.appMessages))
	api.HandleFunc("DELETE "+p+"/conversations/{convID}", s.public(s.appDeleteConversation))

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
	a, err := s.d.Studio.SetPublicLink(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), in.Enabled, in.NewLink)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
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
	k, secret, err := s.d.Studio.CreateAPIKey(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), in.Name)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"key": k, "secret": secret})
}

func (s *Server) deleteAPIKey(w http.ResponseWriter, r *http.Request) {
	err := s.d.Studio.DeleteAPIKey(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), r.PathValue("keyID"))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// End-user endpoints, shared by the public page and the Service API.

type appHandler func(w http.ResponseWriter, r *http.Request, v studio.Visitor)

const visitorCookie = "mercury_visitor"

// public identifies a public-page visitor by a random cookie it hands out.
func (s *Server) public(h appHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && !s.appLimit.allow("ip:"+s.clientIP(r)) {
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many messages, try again in a minute")
			return
		}
		id := ""
		if c, err := r.Cookie(visitorCookie); err == nil && len(c.Value) == 22 {
			id = c.Value
		} else {
			b := make([]byte, 16)
			_, _ = rand.Read(b)
			id = base64.RawURLEncoding.EncodeToString(b)
			http.SetCookie(w, &http.Cookie{Name: visitorCookie, Value: id, Path: "/api/v1/public/",
				MaxAge: int((365 * 24 * time.Hour).Seconds()), HttpOnly: true, Secure: s.d.Secure, SameSite: http.SameSiteLaxMode})
		}
		h(w, r, studio.PublicVisitor(r.PathValue("code"), id))
	}
}

// service authenticates a Service API call by its key; the end user is the
// "user" query parameter or body field.
func (s *Server) service(h appHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || !strings.HasPrefix(secret, "mk-") {
			writeError(w, http.StatusUnauthorized, "invalid_api_key", "send the assistant's API key as Authorization: Bearer mk-...")
			return
		}
		if !s.keyLimit.allow("key:" + secret) {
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
	writeJSON(w, http.StatusOK, res)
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
