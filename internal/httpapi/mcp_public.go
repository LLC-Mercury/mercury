package httpapi

import (
	"net/http"

	"mercury/internal/flow"
	"mercury/internal/launch"
)

// MCP at the public link: /mcp/{code} is the same server as /mcp, for an app
// whose page is public. No API key is needed, so it follows the page's rules:
// the link must be on, members-only pages are refused, and every call counts
// against the same per-IP and per-visitor limits as the page. The caller is
// the app's pseudonymous end user, as on the page.
func (s *Server) mcpPublic(w http.ResponseWriter, r *http.Request) {
	if !s.appLimit.allow("ip:" + s.clientIP(r)) {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many requests, try again in a minute")
		return
	}
	p, err := s.d.Launch.Resolve(r.Context(), r.PathValue("code"))
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	if p.Site.Access != "link" {
		// An MCP client cannot sign in as an orbit member.
		writeError(w, http.StatusForbidden, "members_only", "this app's page is for orbit members only, so it has no public MCP endpoint")
		return
	}
	// An MCP client keeps no cookie. The visitor header names it when it
	// sends one; otherwise the caller's address does, so a conversation can
	// be continued from the same place.
	id := r.Header.Get(visitorHeader)
	if !validVisitorID(id) {
		id = "ip:" + s.clientIP(r)
	}
	v := visitor{page: p, id: id, code: r.PathValue("code"), name: s.pseudonym(p.ID, id)}
	if !s.appLimit.allow("vis:" + p.ID + ":" + v.name) {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many requests, try again in a minute")
		return
	}
	s.serveMCP(w, r, s.publicBackend(r, v))
}

func (s *Server) publicBackend(r *http.Request, v visitor) mcpBackend {
	if v.page.Kind == launch.KindAssistant {
		return mcpBackend{
			tool: func() (*mcpTool, error) {
				app, err := s.d.Studio.AppInfo(r.Context(), v.studio())
				if err != nil {
					return nil, err
				}
				return assistantTool(app), nil
			},
			call: func(args map[string]any) map[string]any { return s.mcpAsk(r, v.studio(), args) },
		}
	}
	return mcpBackend{
		tool: func() (*mcpTool, error) {
			if s.d.Flows == nil {
				return nil, flow.ErrNotPublished
			}
			form, err := s.d.Flows.LiveForm(r.Context(), v.page.OrbitID, v.page.ID)
			if err != nil {
				return nil, err
			}
			return flowTool(v.page.Name, form), nil
		},
		call: func(args map[string]any) map[string]any {
			res, err := s.d.Flows.RunAsApp(r.Context(), v.page.OrbitID, v.page.ID, "mcp", v.user(), flowInput(args),
				func(string, string) error { return nil }, nil)
			return flowResult(res, err)
		},
	}
}
