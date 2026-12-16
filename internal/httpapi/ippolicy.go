package httpapi

import (
	"errors"
	"net/http"
	"net/netip"
	"strings"

	"mercury/internal/netpolicy"
)

// IP policies: named allowlists an orbit's admins attach to an app's access
// points. The management routes are admin-only; enforcement is ipGuard below.

func (s *Server) registerIPPolicies(api routeMux) {
	const o = "/api/v1/orbits/{orbitID}"
	api.HandleFunc("GET /api/v1/me/ip", s.authed(s.myIP))
	api.HandleFunc("GET "+o+"/ip-policies", s.authed(s.listIPPolicies))
	api.HandleFunc("POST "+o+"/ip-policies", s.authed(s.createIPPolicy))
	api.HandleFunc("PUT "+o+"/ip-policies/{policyID}", s.authed(s.updateIPPolicy))
	api.HandleFunc("DELETE "+o+"/ip-policies/{policyID}", s.authed(s.deleteIPPolicy))
	api.HandleFunc("GET "+o+"/apps/{appID}/ip-policies", s.authed(s.getAppIPPolicies))
	api.HandleFunc("PUT "+o+"/apps/{appID}/ip-policies/{point}", s.authed(s.setAppIPPolicies))
	api.HandleFunc("POST "+o+"/apps/{appID}/ip-policies/{point}/check", s.authed(s.checkAppIPPolicies))
}

// myIP shows the caller's address as the server sees it, so an admin can
// tell whether the proxy settings give the address they expect.
func (s *Server) myIP(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"ip": s.clientIP(r), "trust_proxy": s.d.TrustProxy}
	if s.d.TrustProxy {
		out["forwarded_for"] = r.Header.Get("X-Forwarded-For")
	}
	if host := r.RemoteAddr; host != "" {
		out["remote_addr"] = host
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) ipPolicyError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, netpolicy.ErrNameTaken):
		writeError(w, http.StatusConflict, "ip_policy_name_taken", err.Error())
	case errors.Is(err, netpolicy.ErrTooMany):
		writeError(w, http.StatusConflict, "too_many_ip_policies", err.Error())
	case errors.Is(err, netpolicy.ErrTooManyUsed):
		writeError(w, http.StatusConflict, "too_many_ip_policies", err.Error())
	default:
		s.identityError(w, r, err)
	}
}

func (s *Server) listIPPolicies(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.IPPolicy.List(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.ipPolicyError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "my_ip": s.clientIP(r), "limits": map[string]int{
		"policies": netpolicy.MaxPolicies, "entries": netpolicy.MaxEntries, "per_access_point": netpolicy.MaxPoliciesPerApp}})
}

func (s *Server) createIPPolicy(w http.ResponseWriter, r *http.Request) {
	var in netpolicy.Input
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	p, err := s.d.IPPolicy.Create(r.Context(), orbitID, accountID(r), in)
	if err != nil {
		s.ipPolicyError(w, r, err)
		return
	}
	s.audit(r, orbitID, "ip_policy.create", p.ID, map[string]any{"name": p.Name, "entries": len(p.Entries)})
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) updateIPPolicy(w http.ResponseWriter, r *http.Request) {
	var in netpolicy.Input
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	p, err := s.d.IPPolicy.Update(r.Context(), orbitID, accountID(r), r.PathValue("policyID"), in)
	if err != nil {
		s.ipPolicyError(w, r, err)
		return
	}
	s.audit(r, orbitID, "ip_policy.update", p.ID, map[string]any{"name": p.Name, "entries": len(p.Entries)})
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) deleteIPPolicy(w http.ResponseWriter, r *http.Request) {
	orbitID, id := r.PathValue("orbitID"), r.PathValue("policyID")
	name := ""
	if p, err := s.d.IPPolicy.Get(r.Context(), orbitID, accountID(r), id); err == nil {
		name = p.Name
	}
	if err := s.d.IPPolicy.Delete(r.Context(), orbitID, accountID(r), id); err != nil {
		s.ipPolicyError(w, r, err)
		return
	}
	s.audit(r, orbitID, "ip_policy.delete", id, map[string]any{"name": name})
	w.WriteHeader(http.StatusNoContent)
}

// appIPState is what an app's access point page shows: the policies on each
// access point and whether the caller's own address would pass.
func (s *Server) appIPState(r *http.Request, orbitID, appID string) (map[string]any, error) {
	a, err := s.d.IPPolicy.AppAssignments(r.Context(), orbitID, accountID(r), appID)
	if err != nil {
		return nil, err
	}
	me, ok := netpolicy.ParseIP(s.clientIP(r))
	allows := map[string]bool{}
	for _, pt := range a.Points {
		ids := a.Policy[pt]
		if len(ids) == 0 {
			allows[pt] = true
			continue
		}
		allows[pt] = false
		if ok {
			allows[pt], err = s.d.IPPolicy.WouldAllow(r.Context(), orbitID, accountID(r), ids, me)
			if err != nil {
				return nil, err
			}
		}
	}
	return map[string]any{"kind": a.Kind, "points": a.Points, "policies": a.Policy, "my_ip": s.clientIP(r), "allows_me": allows}, nil
}

func (s *Server) getAppIPPolicies(w http.ResponseWriter, r *http.Request) {
	out, err := s.appIPState(r, r.PathValue("orbitID"), r.PathValue("appID"))
	if err != nil {
		s.ipPolicyError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type policyIDs struct {
	PolicyIDs []string `json:"policy_ids"`
}

func (s *Server) setAppIPPolicies(w http.ResponseWriter, r *http.Request) {
	var in policyIDs
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID, appID, point := r.PathValue("orbitID"), r.PathValue("appID"), r.PathValue("point")
	if err := s.d.IPPolicy.SetAppPolicies(r.Context(), orbitID, accountID(r), appID, point, in.PolicyIDs); err != nil {
		s.ipPolicyError(w, r, err)
		return
	}
	s.audit(r, orbitID, "ip_policy.assign", appID, map[string]any{"access_point": point, "policy_ids": in.PolicyIDs})
	out, err := s.appIPState(r, orbitID, appID)
	if err != nil {
		s.ipPolicyError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// checkAppIPPolicies tells whether the caller's address would pass the given
// policies, before they are saved.
func (s *Server) checkAppIPPolicies(w http.ResponseWriter, r *http.Request) {
	var in policyIDs
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	ip := s.clientIP(r)
	allowed := false
	if me, ok := netpolicy.ParseIP(ip); ok {
		var err error
		if allowed, err = s.d.IPPolicy.WouldAllow(r.Context(), r.PathValue("orbitID"), accountID(r), in.PolicyIDs, me); err != nil {
			s.ipPolicyError(w, r, err)
			return
		}
	} else if len(in.PolicyIDs) == 0 {
		allowed = true
	}
	writeJSON(w, http.StatusOK, map[string]any{"ip": ip, "allowed": allowed})
}

// --- enforcement ----------------------------------------------------------

// accessPoint classifies a request for the guard: which access point it
// reaches and how it names its app. ok is false for everything the policies
// do not cover (the console's own routes above all).
func accessPoint(r *http.Request) (point string, t netpolicy.Target, ok bool) {
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/api/v1/public/"):
		code, _, _ := strings.Cut(strings.TrimPrefix(p, "/api/v1/public/"), "/")
		if code == "" || code == "waits" { // wait links belong to one run, not to an app page
			return "", t, false
		}
		return netpolicy.PointWeb, netpolicy.Target{By: netpolicy.ByCode, Ref: code}, true
	case strings.HasPrefix(p, "/c/"):
		code, _, _ := strings.Cut(strings.TrimPrefix(p, "/c/"), "/")
		if code == "" {
			return "", t, false
		}
		return netpolicy.PointWeb, netpolicy.Target{By: netpolicy.ByCode, Ref: code}, true
	case strings.HasPrefix(p, "/api/v1/service/"):
		if k, ok := bearer(r); ok {
			if strings.HasPrefix(k, "mkb-") {
				return netpolicy.PointKnowledge, netpolicy.Target{By: netpolicy.ByKey, Ref: k}, true
			}
			return netpolicy.PointAPI, netpolicy.Target{By: netpolicy.ByKey, Ref: k}, true
		}
	case p == "/mcp":
		if k, ok := bearer(r); ok {
			return netpolicy.PointMCP, netpolicy.Target{By: netpolicy.ByKey, Ref: k}, true
		}
	case strings.HasPrefix(p, "/mcp/"):
		code, _, _ := strings.Cut(strings.TrimPrefix(p, "/mcp/"), "/")
		if code != "" {
			return netpolicy.PointMCP, netpolicy.Target{By: netpolicy.ByCode, Ref: code}, true
		}
	case strings.HasPrefix(p, "/x/"):
		if tok, _, _ := strings.Cut(strings.TrimPrefix(p, "/x/"), "/"); tok != "" {
			return netpolicy.PointEndpoint, netpolicy.Target{By: netpolicy.ByEndpoint, Ref: tok}, true
		}
	case strings.HasPrefix(p, "/api/v1/hooks/"):
		if tok, _, _ := strings.Cut(strings.TrimPrefix(p, "/api/v1/hooks/"), "/"); tok != "" {
			return netpolicy.PointWebhook, netpolicy.Target{By: netpolicy.ByHook, Ref: tok}, true
		}
	}
	return "", t, false
}

func bearer(r *http.Request) (string, bool) {
	k, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return k, ok && k != ""
}

// ipGuard refuses requests to a guarded access point from an address no
// policy on it allows (403 ip_not_allowed). The address is s.clientIP, which
// reads X-Forwarded-For only under -trust-proxy. It runs before the endpoint,
// so a blocked caller learns nothing about keys, tokens or codes.
func (s *Server) ipGuard(next http.Handler) http.Handler {
	if s.d.IPPolicy == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		point, t, ok := accessPoint(r)
		if !ok || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		ip, known := netpolicy.ParseIP(s.clientIP(r))
		allowed, err := s.d.IPPolicy.Allowed(r.Context(), t, point, netip.Addr(ip), known)
		switch {
		case err != nil:
			s.d.Log.Error("ip policy check failed", "err", err)
			writeError(w, http.StatusServiceUnavailable, "ip_check_unavailable", "could not check the IP policy, try again")
		case !allowed:
			if strings.HasPrefix(r.URL.Path, "/c/") {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte("403: this page is not available from your IP address (ip_not_allowed)\n"))
				return
			}
			writeError(w, http.StatusForbidden, "ip_not_allowed", "access from your IP address is not allowed for this app")
		default:
			next.ServeHTTP(w, r)
		}
	})
}
