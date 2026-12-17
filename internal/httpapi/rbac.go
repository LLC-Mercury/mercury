package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"mercury/internal/identity"
)

// Custom roles are an overlay on the fixed roles. The services keep checking
// the member's base role; this middleware runs first and, for a member who
// holds a custom role, refuses what the role does not allow (403 role_forbids)
// or hides items outside its allow-list (404). It can only take permissions
// away. Public, service-key, MCP and webhook routes never reach it: it only
// looks at /api/v1/orbits/{orbitID}/....

const orbitPrefix = "/api/v1/orbits/{orbitID}"

// rule says what a route needs. areas are the areas it touches; the member's
// custom role must reach level in every one of them (or in any one, when
// anyOf). An empty level means "by method": view for GET and HEAD, edit
// otherwise. A route with no areas is open to every member (the service still
// checks the base role).
type rule struct {
	areas []string
	anyOf bool
	level string
	// creates lists the areas in which the route makes new items. A role with
	// an item allow-list in such an area cannot create, since the new item
	// would be outside its list.
	creates []string
	// filter is the area whose items a list response is cut down to.
	filter string
	// appQuery: the route reads one app from ?app= and reports across apps when
	// it is empty. A role with assistant or flow item lists must name an
	// allowed app, since the cross-app view would show the hidden ones.
	appQuery bool
}

var (
	open = rule{}
	// use rules: reading or using something, whatever the method.
	asView = func(areas ...string) rule { return rule{areas: areas, level: identity.AccessView} }
	byVerb = func(areas ...string) rule { return rule{areas: areas} }
	asEdit = func(areas ...string) rule { return rule{areas: areas, level: identity.AccessEdit} }
	// anyView: seeing the thing is enough in any one of the areas (pickers).
	anyView = func(areas ...string) rule { return rule{areas: areas, anyOf: true, level: identity.AccessView} }
)

func (r rule) creating(areas ...string) rule { r.creates = areas; return r }
func (r rule) listing(area string) rule      { r.filter = area; return r }
func (r rule) appFiltered() rule             { r.appQuery = true; return r }

const (
	aAssistants = identity.AreaAssistants
	aFlows      = identity.AreaFlows
	aLibraries  = identity.AreaLibraries
	aTools      = identity.AreaTools
	aLaunch     = identity.AreaLaunch
	aSpend      = identity.AreaSpend
	aMembers    = identity.AreaMembers
	aSettings   = identity.AreaSettings
)

// orbitRules classifies every orbit route, keyed by "METHOD /path-after-the-orbit".
// A test fails when a registered orbit route is missing here.
//
// Rule of thumb: using a thing (chat, run, search, read) is "view"; changing
// its definition is "edit". The base role still decides who may use or change.
var orbitRules = map[string]rule{
	// The orbit itself and its live event stream: every member.
	"GET ":             open,
	"GET /events":      open, // filtered per event in orbitEvents
	"GET /permissions": open,

	// Renaming, deleting and handing over the orbit: owner-only management
	// (the base role decides who; a custom role needs settings edit access).
	"PATCH ":      asEdit(aSettings),
	"DELETE ":     asEdit(aSettings),
	"POST /owner": asEdit(aSettings),

	// Members, invitations, custom roles.
	"GET /members":                    byVerb(aMembers),
	"PATCH /members/{accountID}":      byVerb(aMembers),
	"DELETE /members/{accountID}":     byVerb(aMembers),
	"PUT /members/{accountID}/role":   byVerb(aMembers),
	"GET /invites":                    byVerb(aMembers),
	"POST /invites":                   byVerb(aMembers),
	"DELETE /invites/{inviteID}":      byVerb(aMembers),
	"POST /invites/{inviteID}/resend": byVerb(aMembers),
	"GET /roles":                      byVerb(aMembers),
	"POST /roles":                     byVerb(aMembers),
	"PUT /roles/{roleID}":             byVerb(aMembers),
	"DELETE /roles/{roleID}":          byVerb(aMembers),

	// Orbit settings: providers and keys, notification channels, plan, audit.
	"GET /settings":                  byVerb(aSettings),
	"PUT /settings":                  byVerb(aSettings),
	"GET /audit":                     byVerb(aSettings),
	"GET /audit/export":              byVerb(aSettings),
	"GET /plan":                      byVerb(aSettings),
	"POST /billing/checkout":         asEdit(aSettings),
	"POST /billing/portal":           asEdit(aSettings),
	"GET /channels":                  byVerb(aSettings),
	"PUT /channels/telegram":         byVerb(aSettings),
	"DELETE /channels/telegram":      byVerb(aSettings),
	"GET /channels/telegram/chats":   byVerb(aSettings),
	"POST /channels/test":            asEdit(aSettings),
	"GET /providers":                 anyView(aSettings, aAssistants, aFlows, aLibraries),
	"POST /providers":                byVerb(aSettings),
	"DELETE /providers/{credID}":     byVerb(aSettings),
	"GET /providers/{credID}/models": anyView(aSettings, aAssistants, aFlows, aLibraries),

	// IP policies (admin-only in the service) and the file security scan.
	"GET /ip-policies":                             byVerb(aSettings),
	"POST /ip-policies":                            byVerb(aSettings),
	"PUT /ip-policies/{policyID}":                  byVerb(aSettings),
	"DELETE /ip-policies/{policyID}":               byVerb(aSettings),
	"GET /apps/{appID}/ip-policies":                byVerb(aSettings),
	"PUT /apps/{appID}/ip-policies/{point}":        byVerb(aSettings),
	"POST /apps/{appID}/ip-policies/{point}/check": asView(aSettings),
	"GET /file-scan":                               byVerb(aSettings),
	"PUT /file-scan":                               byVerb(aSettings),
	"GET /file-scan/blocked":                       byVerb(aSettings),

	// Workspace branding (any member reads; the service lets only owners and
	// admins change), archived logs (owners and admins in the service) and the
	// "Get started" card (every member, their own choice only).
	"GET /branding":                               open,
	"PUT /branding":                               byVerb(aSettings),
	"POST /branding/logo":                         byVerb(aSettings),
	"DELETE /branding/logo":                       byVerb(aSettings),
	"GET /log-archive":                            byVerb(aSettings),
	"PUT /log-archive":                            byVerb(aSettings),
	"GET /log-archive/files":                      byVerb(aSettings),
	"GET /log-archive/files/{archiveID}/download": byVerb(aSettings),
	"DELETE /log-archive/files/{archiveID}":       byVerb(aSettings),
	"GET /onboarding":                             open,
	"PUT /onboarding":                             open,

	// Spend.
	"GET /usage":  byVerb(aSpend),
	"PUT /budget": byVerb(aSpend),
	"GET /prices": byVerb(aSpend),
	"PUT /prices": byVerb(aSpend),

	// Assistants.
	"GET /assistants":                                               byVerb(aAssistants).listing(aAssistants),
	"POST /assistants":                                              byVerb(aAssistants).creating(aAssistants),
	"GET /assistants/{assistantID}":                                 byVerb(aAssistants),
	"PUT /assistants/{assistantID}":                                 byVerb(aAssistants),
	"DELETE /assistants/{assistantID}":                              byVerb(aAssistants),
	"GET /assistants/{assistantID}/conversations":                   byVerb(aAssistants),
	"DELETE /assistants/{assistantID}/conversations/{convID}":       byVerb(aAssistants),
	"GET /assistants/{assistantID}/conversations/{convID}/messages": byVerb(aAssistants),
	"POST /assistants/{assistantID}/chat":                           asView(aAssistants),
	"POST /assistants/{assistantID}/compare":                        asView(aAssistants),
	"GET /assistants/{assistantID}/api-keys":                        byVerb(aAssistants),
	"POST /assistants/{assistantID}/api-keys":                       byVerb(aAssistants),
	"DELETE /assistants/{assistantID}/api-keys/{keyID}":             byVerb(aAssistants),
	"POST /assistants/{assistantID}/publish":                        byVerb(aAssistants),
	"PUT /assistants/{assistantID}/public":                          byVerb(aAssistants),
	"GET /assistants/{assistantID}/versions":                        byVerb(aAssistants),
	"POST /assistants/{assistantID}/versions/{versionID}/restore":   byVerb(aAssistants),

	// Flows.
	"GET /flows":                                                 byVerb(aFlows).listing(aFlows),
	"POST /flows":                                                byVerb(aFlows).creating(aFlows),
	"POST /flows/validate":                                       asView(aFlows),
	"GET /flows/{flowID}":                                        byVerb(aFlows),
	"PATCH /flows/{flowID}":                                      byVerb(aFlows),
	"DELETE /flows/{flowID}":                                     byVerb(aFlows),
	"POST /flows/{flowID}/publish":                               byVerb(aFlows),
	"PUT /flows/{flowID}/public":                                 byVerb(aFlows),
	"GET /flows/{flowID}/versions":                               byVerb(aFlows),
	"GET /flows/{flowID}/versions/{versionID}":                   byVerb(aFlows),
	"POST /flows/{flowID}/versions/{versionID}/restore":          byVerb(aFlows),
	"POST /flows/{flowID}/nodes/{nodeID}/run":                    asEdit(aFlows),
	"POST /flows/{flowID}/run":                                   asView(aFlows),
	"GET /flows/{flowID}/runs":                                   byVerb(aFlows),
	"GET /flows/{flowID}/draft-run":                              byVerb(aFlows),
	"GET /flows/{flowID}/runs/{runID}":                           byVerb(aFlows),
	"POST /flows/{flowID}/runs/{runID}/stop":                     asView(aFlows),
	"GET /flows/{flowID}/runs/{runID}/nodes/{nodeRunID}/outputs": byVerb(aFlows),
	"GET /flows/{flowID}/conversations":                          byVerb(aFlows),
	"DELETE /flows/{flowID}/conversations/{conversationID}":      byVerb(aFlows),
	"GET /flows/{flowID}/api-keys":                               byVerb(aFlows),
	"POST /flows/{flowID}/api-keys":                              byVerb(aFlows),
	"DELETE /flows/{flowID}/api-keys/{keyID}":                    byVerb(aFlows),
	"GET /flows/{flowID}/env":                                    byVerb(aFlows),
	"PUT /flows/{flowID}/env":                                    byVerb(aFlows),
	"GET /flows/{flowID}/collab":                                 byVerb(aFlows),
	"POST /flows/{flowID}/collab":                                byVerb(aFlows),
	"GET /flows/{flowID}/triggers":                               byVerb(aFlows),
	"POST /flows/{flowID}/triggers":                              byVerb(aFlows),
	"PATCH /flows/{flowID}/triggers/{triggerID}":                 byVerb(aFlows),
	"DELETE /flows/{flowID}/triggers/{triggerID}":                byVerb(aFlows),
	"POST /flows/{flowID}/triggers/{triggerID}/rotate":           byVerb(aFlows),
	// Snippets: saved groups of flow nodes; they follow the flows area.
	"GET /snippets":                               byVerb(aFlows),
	"POST /snippets":                              byVerb(aFlows),
	"POST /snippets/import":                       byVerb(aFlows),
	"GET /snippets/{snippetID}":                   byVerb(aFlows),
	"PATCH /snippets/{snippetID}":                 byVerb(aFlows),
	"DELETE /snippets/{snippetID}":                byVerb(aFlows),
	"POST /snippets/{snippetID}/duplicate":        asEdit(aFlows),
	"GET /snippets/{snippetID}/export":            byVerb(aFlows),
	"GET /flows/{flowID}/waits":                   byVerb(aFlows),
	"POST /flows/{flowID}/waits/{waitID}/respond": asView(aFlows),

	// Libraries.
	"GET /libraries":                                                           byVerb(aLibraries).listing(aLibraries),
	"POST /libraries":                                                          byVerb(aLibraries).creating(aLibraries),
	"GET /libraries/{libraryID}":                                               byVerb(aLibraries),
	"PUT /libraries/{libraryID}":                                               byVerb(aLibraries),
	"DELETE /libraries/{libraryID}":                                            byVerb(aLibraries),
	"POST /libraries/{libraryID}/search":                                       asView(aLibraries),
	"GET /libraries/{libraryID}/metadata-keys":                                 byVerb(aLibraries),
	"POST /libraries/{libraryID}/qa-import":                                    byVerb(aLibraries),
	"GET /libraries/{libraryID}/documents":                                     byVerb(aLibraries),
	"POST /libraries/{libraryID}/documents":                                    byVerb(aLibraries),
	"GET /libraries/{libraryID}/documents/{documentID}":                        byVerb(aLibraries),
	"PATCH /libraries/{libraryID}/documents/{documentID}":                      byVerb(aLibraries),
	"DELETE /libraries/{libraryID}/documents/{documentID}":                     byVerb(aLibraries),
	"POST /libraries/{libraryID}/documents/{documentID}/actions/{action}":      byVerb(aLibraries),
	"POST /libraries/{libraryID}/documents/{documentID}/preview":               asView(aLibraries),
	"GET /libraries/{libraryID}/documents/{documentID}/passages":               byVerb(aLibraries),
	"PATCH /libraries/{libraryID}/documents/{documentID}/passages/{passageID}": byVerb(aLibraries),
	"GET /libraries/{libraryID}/documents/{documentID}/parents":                byVerb(aLibraries),
	"PATCH /libraries/{libraryID}/documents/{documentID}/parents/{parentID}":   byVerb(aLibraries),
	"GET /libraries/{libraryID}/sources":                                       byVerb(aLibraries),
	"POST /libraries/{libraryID}/sources":                                      byVerb(aLibraries),
	"POST /libraries/{libraryID}/sources/preview":                              byVerb(aLibraries),
	"PATCH /libraries/{libraryID}/sources/{sourceID}":                          byVerb(aLibraries),
	"DELETE /libraries/{libraryID}/sources/{sourceID}":                         byVerb(aLibraries),
	"POST /libraries/{libraryID}/sources/{sourceID}/sync":                      byVerb(aLibraries),
	"GET /knowledge-keys":                                                      byVerb(aLibraries),
	"POST /knowledge-keys":                                                     byVerb(aLibraries),
	"PATCH /knowledge-keys/{keyID}":                                            byVerb(aLibraries),
	"DELETE /knowledge-keys/{keyID}":                                           byVerb(aLibraries),
	"GET /libraries/{libraryID}/pipeline":                                      byVerb(aLibraries),
	"PUT /libraries/{libraryID}/pipeline":                                      byVerb(aLibraries),
	"POST /libraries/{libraryID}/pipeline/reprocess":                           byVerb(aLibraries),
	"POST /libraries/{libraryID}/pipeline/preview":                             asView(aLibraries),

	// External knowledge APIs and data source connections: the settings area
	// (an editor creating an external library may read the list of APIs).
	"GET /external-knowledge-apis":                anyView(aSettings, aLibraries),
	"POST /external-knowledge-apis":               byVerb(aSettings),
	"POST /external-knowledge-apis/check":         byVerb(aSettings),
	"PATCH /external-knowledge-apis/{apiID}":      byVerb(aSettings),
	"DELETE /external-knowledge-apis/{apiID}":     byVerb(aSettings),
	"GET /data-sources":                           byVerb(aSettings),
	"POST /data-sources":                          byVerb(aSettings),
	"POST /data-sources/{connectionID}/reconnect": byVerb(aSettings),
	"DELETE /data-sources/{connectionID}":         byVerb(aSettings),

	// Tools: connectors and plugins.
	"GET /connectors":                anyView(aTools, aAssistants, aFlows),
	"POST /connectors":               byVerb(aTools),
	"POST /connectors/preview":       asEdit(aTools),
	"POST /connectors/plugin-upload": asEdit(aTools),
	"GET /connectors/stdio-commands": byVerb(aTools),
	// Plugin permissions, debugging and endpoints. The services decide by base
	// role (permissions: owners change, members read; debugging and endpoints:
	// admins); the overlay can only take away.
	"GET /plugin-settings":                                 byVerb(aTools),
	"PUT /plugin-settings":                                 byVerb(aSettings),
	"GET /plugins/debug":                                   byVerb(aTools),
	"POST /plugins/debug/keys":                             byVerb(aTools),
	"DELETE /plugins/debug/keys/{keyID}":                   byVerb(aTools),
	"GET /plugins/debug/plugins/{connectorID}/calls":       byVerb(aTools),
	"GET /plugins/endpoints":                               byVerb(aTools),
	"GET /plugins/endpoints/calls":                         byVerb(aTools),
	"POST /plugins/endpoints/{connectorID}/{name}/enable":  byVerb(aTools),
	"POST /plugins/endpoints/{connectorID}/{name}/disable": byVerb(aTools),
	"POST /plugins/endpoints/{connectorID}/{name}/rotate":  byVerb(aTools),
	"GET /connectors/{connectorID}":                        anyView(aTools, aAssistants, aFlows),
	"PATCH /connectors/{connectorID}":                      byVerb(aTools),
	"DELETE /connectors/{connectorID}":                     byVerb(aTools),
	"POST /connectors/{connectorID}/refresh":               asEdit(aTools),
	"POST /connectors/{connectorID}/oauth/start":           asEdit(aTools),
	"POST /connectors/{connectorID}/tools/{tool}/try":      asEdit(aTools),

	// Launch: public pages, insights, annotations, logs. {appID} is an
	// assistant or a flow.
	"GET /apps/{appID}/site":                          byVerb(aLaunch),
	"PUT /apps/{appID}/site":                          byVerb(aLaunch),
	"GET /apps/{appID}/moderation":                    anyView(aAssistants, aFlows),
	"PUT /apps/{appID}/moderation":                    rule{areas: []string{aAssistants, aFlows}, anyOf: true},
	"POST /apps/{appID}/moderation/test":              rule{areas: []string{aAssistants, aFlows}, anyOf: true, level: identity.AccessEdit},
	"GET /apps/{appID}/annotations":                   byVerb(aLaunch),
	"POST /apps/{appID}/annotations":                  byVerb(aLaunch),
	"PUT /apps/{appID}/annotations/{annotationID}":    byVerb(aLaunch),
	"DELETE /apps/{appID}/annotations/{annotationID}": byVerb(aLaunch),
	"POST /apps/{appID}/feedback":                     anyView(aLaunch, aAssistants, aFlows),
	"GET /insights/stats":                             byVerb(aLaunch).appFiltered(),
	"GET /insights/logs":                              byVerb(aLaunch).appFiltered(),
	"GET /insights/conversations/{convID}":            byVerb(aLaunch),
	"GET /insights/export":                            byVerb(aLaunch).appFiltered(),
	"GET /insights/retention":                         byVerb(aLaunch),
	"PUT /insights/retention":                         byVerb(aLaunch),

	// Blueprints and templates build apps (and what they use) out of a file.
	"GET /apps/{appID}/blueprint": byVerb(aAssistants, aFlows),
	// Tags: the list is read through either area; changing one needs edit
	// access to either (the service lets editors make and set tags, admins
	// rename and delete them). Setting an app's tags follows the app's area.
	"GET /tags":                          anyView(aAssistants, aFlows),
	"POST /tags":                         rule{areas: []string{aAssistants, aFlows}, anyOf: true},
	"PATCH /tags/{tagID}":                rule{areas: []string{aAssistants, aFlows}, anyOf: true},
	"DELETE /tags/{tagID}":               rule{areas: []string{aAssistants, aFlows}, anyOf: true},
	"PUT /assistants/{assistantID}/tags": byVerb(aAssistants),
	"PUT /flows/{flowID}/tags":           byVerb(aFlows),
	"POST /apps/{appID}/duplicate":       asEdit(aAssistants, aFlows).creating(aAssistants, aFlows),
	"POST /blueprints":                   asEdit(aAssistants, aFlows).creating(aAssistants, aFlows, aLibraries),
	"POST /templates/{id}/use":           asEdit(aAssistants, aFlows, aLibraries, aTools).creating(aAssistants, aFlows, aLibraries),

	// The marketplace: the catalog is for every member; installing makes
	// connectors and apps, so it needs what both need. Publications are the
	// orbit's own templates (the author and admins export them).
	"GET /marketplace":                          open,
	"GET /marketplace/{id}":                     open,
	"POST /marketplace/{id}/install":            asEdit(aAssistants, aFlows, aLibraries, aTools).creating(aAssistants, aFlows, aLibraries),
	"GET /marketplace/publications/{id}/export": asView(aAssistants, aFlows),
	// Templates people publish: seeing and using them is for members; publishing
	// and deleting change what the gallery offers (the base role and the
	// server's operator list decide who).
	"GET /templates":              anyView(aAssistants, aFlows),
	"GET /templates/{id}":         anyView(aAssistants, aFlows),
	"DELETE /templates/{id}":      asEdit(aAssistants, aFlows),
	"POST /apps/{appID}/template": asEdit(aAssistants, aFlows),
}

// orbitExempt are registered patterns that mention {orbitID} but are not
// member routes of an orbit (the operator console has its own guard).
var orbitExempt = map[string]bool{
	"PUT /api/v1/operator/orbits/{orbitID}/plan": true,
	// The orbit's brand for visitors: public, no sign-in, nothing private in it.
	"GET /api/v1/brand/{orbitID}":      true,
	"GET /api/v1/brand/{orbitID}/logo": true,
}

// ruleKey turns a mux pattern into its key in orbitRules; ok is false for
// patterns outside /api/v1/orbits/{orbitID}.
func ruleKey(pattern string) (key string, ok bool) {
	method, path, found := strings.Cut(pattern, " ")
	if !found {
		return "", false
	}
	rest, ok := strings.CutPrefix(path, orbitPrefix)
	if !ok || (rest != "" && rest[0] != '/') {
		return "", false
	}
	return method + " " + rest, true
}

// --- role cache -----------------------------------------------------------

type roleEntry struct {
	role *identity.CustomRole // nil: a plain role
	ver  uint64
	exp  time.Time
}

// roleCache keeps each member's custom role for a short time. Entries are
// dropped at once when the orbit's roles version moves (any role, assignment
// or membership change), so the TTL is only a backstop.
type roleCache struct {
	mu sync.Mutex
	m  map[string]roleEntry
}

const roleCacheTTL = time.Minute

func (s *Server) memberRole(ctx context.Context, orbitID, account string) (*identity.CustomRole, error) {
	key := orbitID + "\x00" + account
	ver := s.d.Identity.RolesVersion(orbitID)
	now := time.Now()
	s.roles.mu.Lock()
	e, ok := s.roles.m[key]
	s.roles.mu.Unlock()
	if ok && e.ver == ver && now.Before(e.exp) {
		return e.role, nil
	}
	role, err := s.d.Identity.MemberRole(ctx, orbitID, account)
	if err != nil {
		return nil, err
	}
	s.roles.mu.Lock()
	if s.roles.m == nil || len(s.roles.m) > 4096 {
		s.roles.m = map[string]roleEntry{}
	}
	s.roles.m[key] = roleEntry{role: role, ver: ver, exp: now.Add(roleCacheTTL)}
	s.roles.mu.Unlock()
	return role, nil
}

// --- the middleware -------------------------------------------------------

func (s *Server) roleGuard(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v1/orbits/") {
			mux.ServeHTTP(w, r)
			return
		}
		_, pattern := mux.Handler(r)
		key, ok := ruleKey(pattern)
		if !ok {
			mux.ServeHTTP(w, r)
			return
		}
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		account, err := s.d.Identity.VerifyAccess(token)
		if err != nil {
			mux.ServeHTTP(w, r) // the handler answers 401
			return
		}
		params := pathParams(pattern, r.URL.Path)
		orbitID := params["orbitID"]
		role, err := s.memberRole(r.Context(), orbitID, account)
		if err != nil {
			s.d.Log.Error("custom role lookup failed", "err", err)
			writeError(w, http.StatusInternalServerError, "internal", "internal error")
			return
		}
		if role == nil {
			mux.ServeHTTP(w, r)
			return
		}
		rl, known := orbitRules[key]
		if !known {
			writeError(w, http.StatusForbidden, "role_forbids", "your role does not allow this")
			return
		}
		if !allowedByRole(role, rl, r.Method) {
			writeError(w, http.StatusForbidden, "role_forbids", "your role does not allow this")
			return
		}
		for _, area := range rl.creates {
			if len(role.Only[area]) > 0 {
				writeError(w, http.StatusForbidden, "role_forbids", "your role is limited to chosen items and cannot create new ones")
				return
			}
		}
		if rl.appQuery && hasAppList(role) {
			app := r.URL.Query().Get("app")
			if app == "" {
				writeError(w, http.StatusForbidden, "role_forbids", "your role is limited to chosen apps: pass ?app= with one of them")
				return
			}
			params["appID"] = app
		}
		if !s.itemsAllowed(r.Context(), role, orbitID, params) {
			writeError(w, http.StatusNotFound, "not_found", "not found")
			return
		}
		if rl.filter != "" && len(role.Only[rl.filter]) > 0 {
			fw := &filterWriter{ResponseWriter: w, keep: toSet(role.Only[rl.filter])}
			mux.ServeHTTP(fw, r)
			fw.finish()
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func levelFor(rl rule, method string) string {
	if rl.level != "" {
		return rl.level
	}
	if method == http.MethodGet || method == http.MethodHead {
		return identity.AccessView
	}
	return identity.AccessEdit
}

func allowedByRole(role *identity.CustomRole, rl rule, method string) bool {
	if len(rl.areas) == 0 {
		return true
	}
	level := levelFor(rl, method)
	for _, a := range rl.areas {
		ok := role.AtLeast(a, level)
		if rl.anyOf && ok {
			return true
		}
		if !rl.anyOf && !ok {
			return false
		}
	}
	return !rl.anyOf
}

// pathParams reads the {name} segments of pattern out of the request path.
func pathParams(pattern, path string) map[string]string {
	_, p, _ := strings.Cut(pattern, " ")
	ps, rs := strings.Split(p, "/"), strings.Split(path, "/")
	out := map[string]string{}
	for i, seg := range ps {
		if i >= len(rs) {
			break
		}
		if len(seg) > 2 && seg[0] == '{' && seg[len(seg)-1] == '}' {
			out[seg[1:len(seg)-1]] = rs[i]
		}
	}
	return out
}

func hasAppList(role *identity.CustomRole) bool {
	return len(role.Only[aAssistants]) > 0 || len(role.Only[aFlows]) > 0
}

// appVisible reports whether the signed-in member's custom role (if any)
// lets them see the app. Handlers use it where the app is known only from the data.
func (s *Server) appVisible(r *http.Request, appID string) bool {
	orbitID := r.PathValue("orbitID")
	role, err := s.memberRole(r.Context(), orbitID, accountID(r))
	if err != nil {
		return false
	}
	if role == nil || !hasAppList(role) {
		return true
	}
	return s.itemsAllowed(r.Context(), role, orbitID, map[string]string{"appID": appID})
}

// roleRefsAllowed stops a member whose custom role is limited to chosen items
// from reaching, through an app they may edit, an item the role does not list:
// an assistant that searches another library, a flow with a knowledge step on
// it or a step that runs another app. Only references the save adds are
// checked, so a role can still save an app that already pointed outside its
// list (set by someone with wider access). libs and apps are the references
// after the save; before are the ones the item has now.
func (s *Server) roleRefsAllowed(r *http.Request, libs, apps, beforeLibs, beforeApps []string) bool {
	role, err := s.memberRole(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		return false
	}
	if role == nil {
		return true
	}
	ok := func(area string, now, before []string) bool {
		only := role.Only[area]
		if len(only) == 0 {
			return true
		}
		allowed, had := toSet(only), toSet(before)
		for _, id := range now {
			if !allowed[id] && !had[id] {
				return false
			}
		}
		return true
	}
	// A step that runs an app names a saved agent, which is an assistant.
	return ok(aAssistants, apps, beforeApps) && ok(aLibraries, libs, beforeLibs)
}

// graphRefs lists the libraries and apps the steps of a flow graph point at.
func graphRefs(raw []byte) (libs, apps []string) {
	var g struct {
		Nodes []struct {
			Type string          `json:"type"`
			Data json.RawMessage `json:"data"`
		} `json:"nodes"`
	}
	if json.Unmarshal(raw, &g) != nil {
		return nil, nil
	}
	for _, n := range g.Nodes {
		switch n.Type {
		case "knowledge":
			var d struct {
				Libraries []string `json:"libraries"`
			}
			if json.Unmarshal(n.Data, &d) == nil {
				libs = append(libs, d.Libraries...)
			}
		case "agent_app":
			var d struct {
				AgentID string `json:"agent_id"`
			}
			if json.Unmarshal(n.Data, &d) == nil && d.AgentID != "" {
				apps = append(apps, d.AgentID)
			}
		}
	}
	return libs, apps
}

func toSet(ids []string) map[string]bool {
	m := make(map[string]bool, len(ids))
	for _, id := range ids {
		m[id] = true
	}
	return m
}

// itemsAllowed applies the role's per-item allow-lists to the ids in the path.
func (s *Server) itemsAllowed(ctx context.Context, role *identity.CustomRole, orbitID string, params map[string]string) bool {
	check := func(area, id string) bool {
		only := role.Only[area]
		if len(only) == 0 || id == "" {
			return true
		}
		for _, x := range only {
			if x == id {
				return true
			}
		}
		return false
	}
	if !check(aAssistants, params["assistantID"]) || !check(aFlows, params["flowID"]) || !check(aLibraries, params["libraryID"]) {
		return false
	}
	if app := params["appID"]; app != "" && (len(role.Only[aAssistants]) > 0 || len(role.Only[aFlows]) > 0) {
		area := aAssistants
		var n int
		if err := s.d.DB.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM flows WHERE id = ? AND orbit_id = ?`, app, orbitID).Scan(&n); err == nil && n > 0 {
			area = aFlows
		}
		return check(area, app)
	}
	return true
}

// filterWriter holds a list response back and cuts "data" down to the allowed ids.
type filterWriter struct {
	http.ResponseWriter
	keep   map[string]bool
	status int
	buf    bytes.Buffer
}

func (f *filterWriter) WriteHeader(code int) { f.status = code }
func (f *filterWriter) Write(b []byte) (int, error) {
	if f.status == 0 {
		f.status = http.StatusOK
	}
	return f.buf.Write(b)
}

func (f *filterWriter) finish() {
	if f.status == 0 {
		f.status = http.StatusOK
	}
	body := f.buf.Bytes()
	if f.status == http.StatusOK {
		var env map[string]json.RawMessage
		var items []json.RawMessage
		if json.Unmarshal(body, &env) == nil && json.Unmarshal(env["data"], &items) == nil {
			kept := make([]json.RawMessage, 0, len(items))
			for _, it := range items {
				var id struct {
					ID string `json:"id"`
				}
				if json.Unmarshal(it, &id) == nil && f.keep[id.ID] {
					kept = append(kept, it)
				}
			}
			env["data"], _ = json.Marshal(kept)
			body, _ = json.Marshal(env)
		}
	}
	f.ResponseWriter.Header().Del("Content-Length")
	f.ResponseWriter.WriteHeader(f.status)
	_, _ = f.ResponseWriter.Write(body)
}

// eventArea maps an orbit event to the area it reveals; "" means every member.
func eventArea(typ string) string {
	prefix, _, _ := strings.Cut(typ, ".")
	switch prefix {
	case "assistant":
		return aAssistants
	case "flow":
		return aFlows
	case "library":
		return aLibraries
	case "connector":
		return aTools
	case "budget":
		return aSpend
	case "plan", "settings", "provider", "channels":
		return aSettings
	case "member", "invite", "role":
		return aMembers
	}
	return ""
}

// eventVisible reports whether the member may see an orbit event: the area
// must be visible to the role, and a role limited to chosen items sees events
// about those items only.
func (s *Server) eventVisible(ctx context.Context, orbitID, account, typ string, data []byte) bool {
	area := eventArea(typ)
	if area == "" {
		return true
	}
	role, err := s.memberRole(ctx, orbitID, account)
	if err != nil || role == nil {
		return err == nil
	}
	if !role.AtLeast(area, identity.AccessView) {
		return false
	}
	only := role.Only[area]
	if len(only) == 0 || (area != aAssistants && area != aFlows && area != aLibraries) {
		return true
	}
	var ref struct {
		ID        string `json:"id"`
		LibraryID string `json:"library_id"`
	}
	_ = json.Unmarshal(data, &ref)
	id := ref.ID
	if id == "" {
		id = ref.LibraryID
	}
	return toSet(only)[id]
}
