package httpapi

import (
	"context"
	"net/http"
	"time"

	"mercury/internal/identity"
)

// Account and orbit management: renaming and deleting an orbit, handing it to
// another member, changing the password and the list of signed-in sessions.

const sessionKey ctxKey = 2

// sessionID is the caller's own session (refresh-token family), or "" when the
// access token predates sessions.
func sessionID(r *http.Request) string {
	id, _ := r.Context().Value(sessionKey).(string)
	return id
}

func (s *Server) renameOrbit(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	o, err := s.d.Identity.RenameOrbit(r.Context(), orbitID, accountID(r), in.Name)
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	s.d.Bus.Publish(s.orbitTopic(orbitID), "orbit.updated", map[string]string{"name": o.Name})
	writeJSON(w, http.StatusOK, o)
}

func (s *Server) deleteOrbit(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Confirm string `json:"confirm"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	ctx, orbitID, me := r.Context(), r.PathValue("orbitID"), accountID(r)
	role, err := s.d.Identity.Role(ctx, orbitID, me)
	if err == nil && role != identity.RoleOwner {
		err = identity.ErrForbidden
	}
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	// The files are looked up now, while the rows that name them still exist.
	var hashes, runs []string
	if s.d.Library != nil {
		if hashes, err = s.d.Library.OrbitFiles(ctx, orbitID); err != nil {
			s.identityError(w, r, err)
			return
		}
	}
	if s.d.Flows != nil {
		if runs, err = s.d.Flows.OrbitRuns(ctx, orbitID); err != nil {
			s.identityError(w, r, err)
			return
		}
	}
	var agentKeys, plugins []string
	if s.d.Studio != nil {
		if agentKeys, err = s.d.Studio.OrbitAgentFileKeys(ctx, orbitID); err != nil {
			s.identityError(w, r, err)
			return
		}
	}
	if s.d.Connectors != nil {
		if plugins, err = s.d.Connectors.OrbitPluginFiles(ctx, orbitID); err != nil {
			s.identityError(w, r, err)
			return
		}
	}
	if err := s.d.Identity.DeleteOrbit(ctx, orbitID, me, in.Confirm); err != nil {
		s.identityError(w, r, err)
		return
	}
	// The database is committed; now the files go, best effort (a failure is
	// logged, never reported: the orbit is gone either way). Library files and
	// big run outputs, agent files and plugin modules are named by rows that
	// are gone now, so they were looked up above. Archive files and logos live
	// under the orbit's own key prefix, so those are listed. Library files and
	// plugin modules are shared by hash: one another orbit still uses stays.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	if s.d.Library != nil {
		s.d.Library.ReleaseFiles(cleanup, hashes)
	}
	if s.d.Flows != nil {
		s.d.Flows.RemoveOutputs(runs)
	}
	if s.d.Studio != nil {
		s.d.Studio.RemoveBlobs(cleanup, agentKeys)
	}
	if s.d.Connectors != nil {
		s.d.Connectors.ReleasePlugins(cleanup, plugins)
	}
	if s.d.LogArchive != nil {
		if _, err := s.d.LogArchive.PurgeOrbit(cleanup, orbitID); err != nil {
			s.d.Log.Warn("deleting an orbit: removing its log archive files", "orbit", orbitID, "err", err)
		}
	}
	if s.d.Branding != nil {
		if _, err := s.d.Branding.PurgeOrbit(cleanup, orbitID); err != nil {
			s.d.Log.Warn("deleting an orbit: removing its logos", "orbit", orbitID, "err", err)
		}
	}
	s.d.Bus.Publish(s.orbitTopic(orbitID), "orbit.deleted", map[string]string{"id": orbitID})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) transferOwner(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AccountID string `json:"account_id"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID, me := r.PathValue("orbitID"), accountID(r)
	if err := s.d.Identity.TransferOwnership(r.Context(), orbitID, me, in.AccountID); err != nil {
		s.identityError(w, r, err)
		return
	}
	s.d.Bus.Publish(s.orbitTopic(orbitID), "member.updated", map[string]string{"account_id": in.AccountID, "role": identity.RoleOwner})
	s.d.Bus.Publish(s.orbitTopic(orbitID), "member.updated", map[string]string{"account_id": me, "role": identity.RoleAdmin})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Current string `json:"current_password"`
		New     string `json:"new_password"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	passwordLogin := s.d.SSO == nil || !s.d.SSO.PasswordOff
	if err := s.d.Identity.ChangePassword(r.Context(), accountID(r), sessionID(r), in.Current, in.New, passwordLogin); err != nil {
		s.identityError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Identity.Sessions(r.Context(), accountID(r), sessionID(r))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) revokeSession(w http.ResponseWriter, r *http.Request) {
	if err := s.d.Identity.RevokeSession(r.Context(), accountID(r), r.PathValue("id")); err != nil {
		s.identityError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) revokeOtherSessions(w http.ResponseWriter, r *http.Request) {
	n, err := s.d.Identity.RevokeOtherSessions(r.Context(), accountID(r), sessionID(r))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"revoked": n})
}
