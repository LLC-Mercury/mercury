package httpapi

import (
	"net/http"

	"mercury/internal/billing"
	"mercury/internal/identity"
)

// Membership changes are published on the orbit's topic, so every open console
// updates its member list live (SSE).

func (s *Server) orbitTopic(id string) string { return "orbit:" + id }

func (s *Server) changeRole(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Role string `json:"role"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID, target := r.PathValue("orbitID"), r.PathValue("accountID")
	if err := s.d.Identity.ChangeRole(r.Context(), orbitID, accountID(r), target, in.Role); err != nil {
		s.identityError(w, r, err)
		return
	}
	s.d.Bus.Publish(s.orbitTopic(orbitID), "member.updated", map[string]string{"account_id": target, "role": in.Role})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) removeMember(w http.ResponseWriter, r *http.Request) {
	orbitID, target := r.PathValue("orbitID"), r.PathValue("accountID")
	if err := s.d.Identity.RemoveMember(r.Context(), orbitID, accountID(r), target); err != nil {
		s.identityError(w, r, err)
		return
	}
	s.d.Bus.Publish(s.orbitTopic(orbitID), "member.removed", map[string]string{"account_id": target})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listInvites(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Identity.ListInvites(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) createInvite(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email string `json:"email"`
		Role  string `json:"role"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	if !s.planGate(w, r, orbitID, billing.LimitMembers, 1) {
		return
	}
	inv, token, err := s.d.Identity.CreateInvite(r.Context(), orbitID, accountID(r), in.Email, in.Role)
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	s.d.Bus.Publish(s.orbitTopic(orbitID), "invite.created", map[string]string{"id": inv.ID})
	// With email on the server the link is mailed to the invitee; the answer
	// says whether that worked. The link is returned either way, so the inviter
	// can still pass it on by hand (always, when the server has no email).
	var sent bool
	var why string
	if s.d.Notify.EmailConfigured() {
		if s.inviteMailAllowed(orbitID, inv.Email) {
			sent, why = s.mailInvite(r, orbitID, inv.Email, inv.Role, token)
		} else {
			why = "rate_limited"
		}
	}
	writeJSON(w, http.StatusCreated, inviteAnswer(inv, s.publicBase()+"/invite/"+token, sent, why))
}

func inviteAnswer(inv *identity.Invite, link string, sent bool, why string) map[string]any {
	m := map[string]any{"invite": inv, "url": link, "emailed": sent}
	if why != "" {
		m["email_error"] = why
	}
	return m
}

// resendInvite sends a pending invitation again, by email. Only hashes of
// tokens are kept, so this gives the invite a new link (and seven new days);
// the old link stops working.
func (s *Server) resendInvite(w http.ResponseWriter, r *http.Request) {
	orbitID, inviteID := r.PathValue("orbitID"), r.PathValue("inviteID")
	if !s.d.Notify.EmailConfigured() {
		writeError(w, http.StatusConflict, "email_not_configured", "this server cannot send email; copy the link instead")
		return
	}
	old, err := s.d.Identity.PendingInvite(r.Context(), orbitID, accountID(r), inviteID)
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	if !s.inviteMailAllowed(orbitID, old.Email) {
		w.Header().Set("Retry-After", "600")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "this invitation was sent too often, try again later")
		return
	}
	inv, token, err := s.d.Identity.ResendInvite(r.Context(), orbitID, accountID(r), inviteID)
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	s.d.Bus.Publish(s.orbitTopic(orbitID), "invite.revoked", map[string]string{"id": inviteID})
	s.d.Bus.Publish(s.orbitTopic(orbitID), "invite.created", map[string]string{"id": inv.ID})
	sent, why := s.mailInvite(r, orbitID, inv.Email, inv.Role, token)
	writeJSON(w, http.StatusOK, inviteAnswer(inv, s.publicBase()+"/invite/"+token, sent, why))
}

func (s *Server) revokeInvite(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	if err := s.d.Identity.RevokeInvite(r.Context(), orbitID, accountID(r), r.PathValue("inviteID")); err != nil {
		s.identityError(w, r, err)
		return
	}
	s.d.Bus.Publish(s.orbitTopic(orbitID), "invite.revoked", map[string]string{"id": r.PathValue("inviteID")})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) previewInvite(w http.ResponseWriter, r *http.Request) {
	p, err := s.d.Identity.PreviewInvite(r.Context(), r.PathValue("token"))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) acceptInvite(w http.ResponseWriter, r *http.Request) {
	if !s.inviteSeat(w, r) {
		return
	}
	o, m, err := s.d.Identity.AcceptInvite(r.Context(), r.PathValue("token"), accountID(r))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	if m != nil {
		s.d.Bus.Publish(s.orbitTopic(o.ID), "member.joined", m)
	}
	writeJSON(w, http.StatusOK, o)
}
