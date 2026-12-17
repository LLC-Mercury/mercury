package httpapi

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"mercury/internal/identity"
)

// Cookie names. The refresh token lives in an HttpOnly cookie scoped to the auth
// endpoints; the access token is returned in the body and kept in memory by the SPA.
// The CSRF cookie is readable by the SPA, which echoes it in X-CSRF-Token
// (double-submit) on refresh and logout.
const (
	refreshCookie = "mercury_rt"
	csrfCookie    = "mercury_csrf"
	csrfHeader    = "X-CSRF-Token"
	authPath      = "/api/v1/auth"
)

type sessionResponse struct {
	AccessToken     string         `json:"access_token"`
	AccessExpiresAt time.Time      `json:"access_expires_at"`
	Account         sessionAccount `json:"account"`
}

// sessionAccount is the signed-in account plus what the console needs at
// once: whether the person is an operator (the console shows the operator
// area, with plans and Python, only then).
type sessionAccount struct {
	identity.Account
	Operator bool `json:"operator,omitempty"`
}

func (s *Server) writeSession(w http.ResponseWriter, r *http.Request, status int, sess *identity.Session) {
	csrf := make([]byte, 24)
	rand.Read(csrf)
	//nolint:gosec // Secure follows the deployment's TLS setting (plain HTTP only for local development)
	http.SetCookie(w, &http.Cookie{
		Name: refreshCookie, Value: sess.RefreshToken, Path: authPath,
		Expires: sess.RefreshExpiresAt, HttpOnly: true, Secure: s.d.Secure, SameSite: http.SameSiteStrictMode,
	})
	//nolint:gosec // Secure follows the deployment's TLS setting (plain HTTP only for local development); HttpOnly stays off: the console reads this CSRF cookie to echo it in a header
	http.SetCookie(w, &http.Cookie{
		Name: csrfCookie, Value: base64.RawURLEncoding.EncodeToString(csrf), Path: "/",
		Expires: sess.RefreshExpiresAt, Secure: s.d.Secure, SameSite: http.SameSiteStrictMode,
	})
	op := s.d.Billing != nil && s.d.Billing.IsOperator(r.Context(), sess.Account.ID)
	writeJSON(w, status, sessionResponse{AccessToken: sess.AccessToken, AccessExpiresAt: sess.AccessExpiresAt, Account: sessionAccount{sess.Account, op}})
}

func (s *Server) clearSession(w http.ResponseWriter) {
	for _, c := range []struct{ name, path string }{{refreshCookie, authPath}, {csrfCookie, "/"}} {
		http.SetCookie(w, &http.Cookie{Name: c.name, Value: "", Path: c.path, MaxAge: -1, HttpOnly: c.name == refreshCookie, //nolint:gosec // Secure follows the deployment's TLS setting (plain HTTP only for local development); HttpOnly is off for the CSRF cookie, which the console reads
			Secure: s.d.Secure, SameSite: http.SameSiteStrictMode})
	}
}

func (s *Server) checkCSRF(r *http.Request) bool {
	c, err := r.Cookie(csrfCookie)
	if err != nil || c.Value == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(c.Value), []byte(r.Header.Get(csrfHeader))) == 1
}

func (s *Server) meta2client(r *http.Request) identity.ClientMeta {
	return identity.ClientMeta{UserAgent: r.UserAgent(), IP: s.clientIP(r)}
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	if !s.d.AllowSignup {
		writeError(w, http.StatusForbidden, "signup_disabled", "registration is disabled on this server")
		return
	}
	var in struct {
		Email     string `json:"email"`
		Password  string `json:"password"`
		Name      string `json:"name"`
		Locale    string `json:"locale"`
		OrbitName string `json:"orbit_name"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	sess, err := s.d.Identity.Register(r.Context(), identity.RegisterInput{
		Email: in.Email, Password: in.Password, Name: in.Name, Locale: in.Locale, OrbitName: in.OrbitName,
	}, s.meta2client(r))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	s.writeSession(w, r, http.StatusCreated, sess)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	sess, err := s.d.Identity.Login(r.Context(), in.Email, in.Password, s.meta2client(r))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	s.writeSession(w, r, http.StatusOK, sess)
}

func (s *Server) refresh(w http.ResponseWriter, r *http.Request) {
	if !s.checkCSRF(r) {
		writeError(w, http.StatusForbidden, "csrf", "missing or invalid CSRF token")
		return
	}
	c, err := r.Cookie(refreshCookie)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "no session")
		return
	}
	sess, err := s.d.Identity.Refresh(r.Context(), c.Value, s.meta2client(r))
	if err != nil {
		if errors.Is(err, identity.ErrRefreshReused) {
			s.d.Log.Warn("refresh token reuse detected; session family revoked", "ip", s.clientIP(r))
		}
		s.clearSession(w)
		s.identityError(w, r, err)
		return
	}
	s.writeSession(w, r, http.StatusOK, sess)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if !s.checkCSRF(r) {
		writeError(w, http.StatusForbidden, "csrf", "missing or invalid CSRF token")
		return
	}
	if c, err := r.Cookie(refreshCookie); err == nil {
		if err := s.d.Identity.Logout(r.Context(), c.Value); err != nil {
			s.identityError(w, r, err)
			return
		}
	}
	s.clearSession(w)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	acc, err := s.d.Identity.Account(r.Context(), accountID(r))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	hasPassword, _ := s.d.Identity.HasPassword(r.Context(), acc.ID)
	writeJSON(w, http.StatusOK, struct {
		*identity.Account
		Operator    bool `json:"operator,omitempty"`
		HasPassword bool `json:"has_password"`
	}{acc, s.d.Billing != nil && s.d.Billing.IsOperator(r.Context(), acc.ID), hasPassword})
}

func (s *Server) listOrbits(w http.ResponseWriter, r *http.Request) {
	orbits, err := s.d.Identity.ListOrbits(r.Context(), accountID(r))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": orbits})
}

func (s *Server) createOrbit(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	o, err := s.d.Identity.CreateOrbit(r.Context(), accountID(r), in.Name)
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, o)
}

func (s *Server) getOrbit(w http.ResponseWriter, r *http.Request) {
	o, err := s.d.Identity.GetOrbit(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, o)
}

func (s *Server) listMembers(w http.ResponseWriter, r *http.Request) {
	m, err := s.d.Identity.ListMembers(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": m})
}

// orbitEvents streams an orbit's events as Server-Sent Events. Clients resume with
// the Last-Event-ID header (or ?last_event_id=). The SPA reads it with fetch(), so
// the Authorization header works (EventSource cannot send headers).
func (s *Server) orbitEvents(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	if _, err := s.d.Identity.Role(r.Context(), orbitID, accountID(r)); err != nil {
		s.identityError(w, r, err)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal", "streaming unsupported")
		return
	}
	last := r.Header.Get("Last-Event-ID")
	if last == "" {
		last = r.URL.Query().Get("last_event_id")
	}
	lastID, _ := strconv.ParseUint(last, 10, 64)

	me := accountID(r)
	sub := s.d.Bus.Subscribe("orbit:"+orbitID, lastID)
	defer sub.Close()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, "retry: 3000\n\n")
	if sub.Gap {
		_, _ = fmt.Fprint(w, "event: reset\ndata: {}\n\n")
	}
	for _, ev := range sub.Replay {
		if !s.eventVisible(r.Context(), orbitID, me, ev.Type, ev.Data) {
			continue
		}
		_, _ = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.ID, ev.Type, ev.Data)
	}
	flusher.Flush()

	heartbeat := time.NewTicker(20 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if !s.stillAuthed(r) {
				return
			}
			_, _ = fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case ev, ok := <-sub.C:
			if !ok {
				return // too slow; the client reconnects and resumes
			}
			if s.eventVisible(r.Context(), orbitID, me, ev.Type, ev.Data) {
				_, _ = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.ID, ev.Type, ev.Data)
				flusher.Flush()
			}
			if ev.Type == "member.removed" && removedSelf(ev.Data, me) {
				return // no longer a member: stop streaming this orbit
			}
			if ev.Type == "orbit.deleted" {
				return // the orbit is gone
			}
		}
	}
}

// identityError maps service errors to HTTP responses without leaking internals.
func (s *Server) identityError(w http.ResponseWriter, r *http.Request, err error) {
	var ve *identity.ValidationError
	switch {
	case errors.As(err, &ve):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]apiError{"error": {Code: "validation", Message: ve.Message, Field: ve.Field, Reason: ve.Reason}})
	case errors.Is(err, identity.ErrEmailTaken):
		writeError(w, http.StatusConflict, "email_taken", "this email is already registered")
	case errors.Is(err, identity.ErrInvalidCredentials):
		writeError(w, http.StatusUnauthorized, "invalid_credentials", "invalid email or password")
	case errors.Is(err, identity.ErrAccountDisabled):
		writeError(w, http.StatusForbidden, "account_disabled", "account is disabled")
	case errors.Is(err, identity.ErrRefreshInvalid), errors.Is(err, identity.ErrRefreshReused):
		writeError(w, http.StatusUnauthorized, "session_expired", "session expired, please sign in again")
	case errors.Is(err, identity.ErrResetInvalid):
		writeError(w, http.StatusGone, "reset_invalid", "this link is invalid, expired or already used")
	case errors.Is(err, identity.ErrInviteInvalid):
		writeError(w, http.StatusGone, "invite_invalid", "this invite is invalid, expired or already used")
	case errors.Is(err, identity.ErrInviteEmailMismatch):
		writeError(w, http.StatusForbidden, "invite_email_mismatch", "this invite was sent to a different email")
	case errors.Is(err, identity.ErrAlreadyMember):
		writeError(w, http.StatusConflict, "already_member", "this person is already a member")
	case errors.Is(err, identity.ErrRoleNameTaken):
		writeError(w, http.StatusConflict, "role_name_taken", "a role with this name already exists")
	case errors.Is(err, identity.ErrTooManyRoles):
		writeError(w, http.StatusConflict, "too_many_roles", "too many custom roles")
	case errors.Is(err, identity.ErrLastOwner):
		writeError(w, http.StatusConflict, "last_owner", "an orbit must keep at least one owner")
	case errors.Is(err, identity.ErrPasswordLoginOff):
		writeError(w, http.StatusForbidden, "password_login_disabled", "password sign-in is disabled; use single sign-on")
	case errors.Is(err, identity.ErrForbidden):
		writeError(w, http.StatusForbidden, "forbidden", "you do not have access to this resource")
	case errors.Is(err, identity.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "not found")
	case errors.Is(err, identity.ErrBusy):
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusServiceUnavailable, "busy", "server is busy, retry shortly")
	default:
		s.d.Log.Error("request failed", "path", redactPath(r.URL.Path), "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
	}
}

func removedSelf(data []byte, me string) bool {
	return bytes.Contains(data, []byte(`"account_id":"`+me+`"`))
}
