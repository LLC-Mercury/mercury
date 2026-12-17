package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"mercury/internal/notify"
)

// Password reset by email.
//
//	POST /api/v1/auth/password/forgot       {email}            202, always the same answer
//	POST /api/v1/auth/password/reset/check  {token}            204, or 410 when the link is dead
//	POST /api/v1/auth/password/reset        {token, password}  204, or 410, or 422 for a weak password
//
// The first one never says whether the email has an account: the answer, its
// status and (as far as a caller can measure) its time are the same, because
// the account lookup, the token and the email all happen after the answer, in
// the background. It is limited per IP and per email address; both limits count
// addresses that have no account too.

// resetAccepted is the one body of the forgot answer.
var resetAccepted = map[string]string{"status": "accepted"}

// passwordResetOn reports whether the forgot-password flow is offered: email
// works on this server and password sign-in is not replaced by SSO.
func (s *Server) passwordResetOn() bool {
	return s.d.Notify.EmailConfigured() && (s.d.SSO == nil || !s.d.SSO.PasswordOff)
}

func (s *Server) forgotPassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email string `json:"email"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if !s.passwordResetOn() {
		writeError(w, http.StatusConflict, "email_not_configured", "this server cannot send email, so passwords cannot be reset by email")
		return
	}
	email := strings.ToLower(strings.TrimSpace(in.Email))
	// Both budgets are spent whether or not the address has an account.
	if !s.resetIPLimit.allow(s.clientIP(r)) || !s.resetMailLimit.allow(email) {
		w.Header().Set("Retry-After", "600")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many attempts, try again later")
		return
	}
	s.background(func(ctx context.Context) { s.sendResetEmail(ctx, email) })
	writeJSON(w, http.StatusAccepted, resetAccepted)
}

// background runs fn after the response, for at most a minute, with a few
// running at once; when too many already wait on the mail server, fn is dropped.
func (s *Server) background(fn func(ctx context.Context)) {
	select {
	case s.mailSem <- struct{}{}:
	default:
		s.d.Log.Warn("account email dropped: too many are being sent")
		return
	}
	s.mailWG.Add(1)
	go func() {
		defer s.mailWG.Done()
		defer func() { <-s.mailSem }()
		defer func() {
			if v := recover(); v != nil {
				s.d.Log.Error("panic while sending an account email", "panic", v)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		fn(ctx)
	}()
}

// sendResetEmail makes the token and mails the link, when the account exists.
// Nothing here logs the token or the link.
func (s *Server) sendResetEmail(ctx context.Context, email string) {
	req, err := s.d.Identity.RequestPasswordReset(ctx, email)
	if err != nil {
		s.d.Log.Error("password reset: request failed", "err", err)
		return
	}
	if req == nil {
		return
	}
	link := s.publicBase() + "/reset?token=" + url.QueryEscape(req.Token)
	msg := notify.ResetEmail(notify.Lang(req.Locale), "Mercury", req.Email, link, req.HasPassword)
	if err := s.d.Notify.SendEmail(ctx, req.Email, msg); err != nil {
		s.d.Log.Warn("password reset: email not sent", "err", err)
	}
}

func (s *Server) publicBase() string { return strings.TrimRight(s.d.PublicURL, "/") }

func (s *Server) checkReset(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if err := s.d.Identity.CheckPasswordReset(r.Context(), in.Token); err != nil {
		s.identityError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) resetPassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if err := s.d.Identity.ResetPassword(r.Context(), in.Token, in.Password); err != nil {
		s.identityError(w, r, err)
		return
	}
	// Every session of the account ended: the browser's refresh cookie is dead too.
	s.clearSession(w)
	w.WriteHeader(http.StatusNoContent)
}

// inviteMailAllowed spends the budgets for one invitation email: a few per
// recipient in an orbit, and a larger one per orbit.
func (s *Server) inviteMailAllowed(orbitID, email string) bool {
	return s.inviteMailLimit.allow(orbitID+":"+strings.ToLower(email)) && s.orbitMailLimit.allow(orbitID)
}

// mailInvite emails an invitation link. It returns whether the email went out,
// and otherwise a code for why it did not (empty when the server has no email).
func (s *Server) mailInvite(r *http.Request, orbitID, email, role, token string) (sent bool, code string) {
	if !s.d.Notify.EmailConfigured() {
		return false, ""
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	inviter, err := s.d.Identity.Account(ctx, accountID(r))
	if err != nil {
		s.d.Log.Error("invite email: inviter lookup failed", "err", err)
		return false, "email_failed"
	}
	orbit, err := s.d.Identity.GetOrbit(ctx, orbitID, inviter.ID)
	if err != nil {
		s.d.Log.Error("invite email: orbit lookup failed", "err", err)
		return false, "email_failed"
	}
	product := "Mercury"
	if s.d.Branding != nil {
		if b, err := s.d.Branding.Public(ctx, orbitID); err == nil && strings.TrimSpace(b.Name) != "" {
			product = b.Name
		}
	}
	lang := notify.Lang(inviter.Locale)
	msg := notify.InviteEmail(lang, product, inviter.Name, orbit.Name, role, email, s.publicBase()+"/invite/"+token)
	if err := s.d.Notify.SendEmail(ctx, email, msg); err != nil {
		var ne *notify.Error
		code = "email_failed"
		if errors.As(err, &ne) {
			code = ne.Code
		}
		s.d.Log.Warn("invite email not sent", "orbit", orbitID, "code", code)
		return false, code
	}
	return true, ""
}
