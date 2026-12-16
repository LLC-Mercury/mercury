package httpapi

import (
	"net/http"

	"mercury/internal/identity"
)

// Custom roles: the endpoints that manage them and tell a member what they
// may use. The enforcement itself is in rbac.go.

func (s *Server) registerRoles(api routeMux) {
	const o = "/api/v1/orbits/{orbitID}"
	api.HandleFunc("GET "+o+"/roles", s.authed(s.listRoles))
	api.HandleFunc("POST "+o+"/roles", s.authed(s.createRole))
	api.HandleFunc("PUT "+o+"/roles/{roleID}", s.authed(s.updateRole))
	api.HandleFunc("DELETE "+o+"/roles/{roleID}", s.authed(s.deleteRole))
	api.HandleFunc("PUT "+o+"/members/{accountID}/role", s.authed(s.assignRole))
	api.HandleFunc("GET "+o+"/permissions", s.authed(s.getPermissions))
}

func (s *Server) listRoles(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Identity.ListRoles(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "areas": identity.Areas})
}

func (s *Server) createRole(w http.ResponseWriter, r *http.Request) {
	var in identity.RoleInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	role, err := s.d.Identity.CreateRole(r.Context(), orbitID, accountID(r), in)
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "role.updated", map[string]string{"id": role.ID})
	writeJSON(w, http.StatusCreated, role)
}

func (s *Server) updateRole(w http.ResponseWriter, r *http.Request) {
	var in identity.RoleInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	role, err := s.d.Identity.UpdateRole(r.Context(), orbitID, accountID(r), r.PathValue("roleID"), in)
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "role.updated", map[string]string{"id": role.ID})
	writeJSON(w, http.StatusOK, role)
}

func (s *Server) deleteRole(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	if err := s.d.Identity.DeleteRole(r.Context(), orbitID, accountID(r), r.PathValue("roleID")); err != nil {
		s.identityError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "role.updated", map[string]string{"id": r.PathValue("roleID")})
	w.WriteHeader(http.StatusNoContent)
}

// assignRole sets (or, with an empty role_id, clears) a member's custom role.
func (s *Server) assignRole(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RoleID string `json:"role_id"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID, target := r.PathValue("orbitID"), r.PathValue("accountID")
	if err := s.d.Identity.AssignRole(r.Context(), orbitID, accountID(r), target, in.RoleID); err != nil {
		s.identityError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "member.updated", map[string]string{"account_id": target})
	s.publishOrbit(orbitID, "role.updated", map[string]string{"account_id": target})
	w.WriteHeader(http.StatusNoContent)
}

// getPermissions tells the console what the signed-in member may use. A member
// with only a plain role has no custom_role and no access map: the base role
// is all there is. The server enforces these limits regardless of what the
// console shows.
func (s *Server) getPermissions(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	base, err := s.d.Identity.Role(r.Context(), orbitID, accountID(r))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	out := map[string]any{"role": base, "custom_role": nil, "access": nil, "only": map[string][]string{}}
	role, err := s.memberRole(r.Context(), orbitID, accountID(r))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	if role != nil {
		out["custom_role"] = map[string]string{"id": role.ID, "name": role.Name}
		out["access"] = role.Access
		if role.Only != nil {
			out["only"] = role.Only
		}
	}
	writeJSON(w, http.StatusOK, out)
}
