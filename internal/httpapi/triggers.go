package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"mercury/internal/trigger"
)

func (s *Server) triggerRoutes(api *http.ServeMux) {
	base := "/api/v1/orbits/{orbitID}/flows/{flowID}/triggers"
	one := base + "/{triggerID}"
	api.HandleFunc("GET "+base, s.authed(s.listTriggers))
	api.HandleFunc("POST "+base, s.authed(s.createTrigger))
	api.HandleFunc("PATCH "+one, s.authed(s.updateTrigger))
	api.HandleFunc("DELETE "+one, s.authed(s.deleteTrigger))
	api.HandleFunc("POST "+one+"/rotate", s.authed(s.rotateTrigger))

	// Webhooks: no session, the token in the address is the key. Each hook
	// may be called about once a second, with bursts of 20.
	limit := newRateLimiter(60, time.Minute, 20)
	api.HandleFunc("POST /api/v1/hooks/{token}", s.fireHook(limit))
}

// webhookInfo is a webhook's address and secret, shown once.
type webhookInfo struct {
	URL    string `json:"url"`
	Token  string `json:"token"`
	Secret string `json:"secret,omitempty"`
	// Header names the signature header when the hook is signed.
	Header string `json:"header,omitempty"`
}

func (s *Server) hookURL(r *http.Request, token string) string {
	base := strings.TrimRight(s.d.PublicURL, "/")
	if base == "" {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		base = scheme + "://" + r.Host
	}
	return base + "/api/v1/hooks/" + token
}

func (s *Server) withCredentials(r *http.Request, t *trigger.Trigger, c *trigger.Credentials) map[string]any {
	out := map[string]any{"trigger": t}
	if c != nil {
		info := webhookInfo{URL: s.hookURL(r, c.Token), Token: c.Token, Secret: c.Secret}
		if c.Secret != "" {
			info.Header = trigger.SignatureHeader
		}
		out["webhook"] = info
	}
	return out
}

func (s *Server) listTriggers(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Triggers.List(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"))
	if err != nil {
		s.triggerError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) createTrigger(w http.ResponseWriter, r *http.Request) {
	var in trigger.Input
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	t, c, err := s.d.Triggers.Create(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"), in)
	if err != nil {
		s.triggerError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, s.withCredentials(r, t, c))
}

func (s *Server) updateTrigger(w http.ResponseWriter, r *http.Request) {
	var in trigger.Input
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	t, err := s.d.Triggers.Update(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"), r.PathValue("triggerID"), in)
	if err != nil {
		s.triggerError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) deleteTrigger(w http.ResponseWriter, r *http.Request) {
	if err := s.d.Triggers.Delete(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"), r.PathValue("triggerID")); err != nil {
		s.triggerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// rotateTrigger issues a new address (and secret) for a webhook. The body is
// optional: {"signed": false} drops the signature, true adds one.
func (s *Server) rotateTrigger(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Signed *bool `json:"signed"`
	}
	if err := decodeJSON(r, &in); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	t, c, err := s.d.Triggers.Rotate(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"), r.PathValue("triggerID"), in.Signed)
	if err != nil {
		s.triggerError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.withCredentials(r, t, c))
}

// fireHook answers POST /api/v1/hooks/{token}: it starts the flow and says
// 202 with the run's ID at once; the run goes on in the background and shows
// in the flow's run history.
func (s *Server) fireHook(limit *rateLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := r.PathValue("token")
		sum := sha256.Sum256([]byte(token))
		if !limit.allow("hook:" + hex.EncodeToString(sum[:12])) {
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many calls to this webhook, try again in a minute")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, trigger.MaxBody)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "the body is larger than 256 KB")
				return
			}
			writeError(w, http.StatusBadRequest, "bad_request", "could not read the body")
			return
		}
		runID, err := s.d.Triggers.Fire(r.Context(), token, r.Header.Get(trigger.SignatureHeader), r.Header.Get(trigger.TimestampHeader), body)
		if err != nil {
			s.triggerError(w, r, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"run_id": runID})
	}
}

func (s *Server) triggerError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, trigger.ErrUnknownHook):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, trigger.ErrBadSignature):
		writeError(w, http.StatusUnauthorized, "bad_signature", "send "+trigger.TimestampHeader+": <unix seconds> and "+
			trigger.SignatureHeader+": sha256=<hex HMAC-SHA256 of \"<timestamp>.<body>\" with the secret>")
	case errors.Is(err, trigger.ErrStale):
		writeError(w, http.StatusUnauthorized, "stale_signature", err.Error())
	case errors.Is(err, trigger.ErrReplay):
		writeError(w, http.StatusConflict, "replayed", err.Error())
	case errors.Is(err, trigger.ErrBadBody):
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
	case errors.Is(err, trigger.ErrChatFlow):
		writeError(w, http.StatusUnprocessableEntity, "trigger_chat_flow", err.Error())
	case errors.Is(err, trigger.ErrTooMany):
		writeError(w, http.StatusConflict, "too_many_triggers", err.Error())
	default:
		s.flowError(w, r, err)
	}
}
