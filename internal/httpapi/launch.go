package httpapi

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"mercury/internal/billing"
	"net/http"
	"strconv"
	"strings"
	"time"

	"mercury/internal/branding"
	"mercury/internal/flow"
	"mercury/internal/launch"
	"mercury/internal/studio"
)

func (s *Server) registerLaunch(api routeMux) {
	const app = "/api/v1/orbits/{orbitID}/apps/{appID}"
	api.HandleFunc("GET "+app+"/site", s.authed(s.getSite))
	api.HandleFunc("PUT "+app+"/site", s.authed(s.putSite))
	api.HandleFunc("GET "+app+"/annotations", s.authed(s.listAnnotations))
	api.HandleFunc("POST "+app+"/annotations", s.authed(s.createAnnotation))
	api.HandleFunc("PUT "+app+"/annotations/{annotationID}", s.authed(s.updateAnnotation))
	api.HandleFunc("DELETE "+app+"/annotations/{annotationID}", s.authed(s.deleteAnnotation))
	api.HandleFunc("POST "+app+"/feedback", s.authed(s.memberFeedback))
	s.registerBlueprints(api)

	const ins = "/api/v1/orbits/{orbitID}/insights"
	api.HandleFunc("GET "+ins+"/stats", s.authed(s.insightStats))
	api.HandleFunc("GET "+ins+"/logs", s.authed(s.insightLogs))
	api.HandleFunc("GET "+ins+"/conversations/{convID}", s.authed(s.insightConversation))
	api.HandleFunc("GET "+ins+"/export", s.authed(s.insightExport))
	api.HandleFunc("GET "+ins+"/retention", s.authed(s.getRetention))
	api.HandleFunc("PUT "+ins+"/retention", s.authed(s.putRetention))

	if s.d.Flows != nil {
		api.HandleFunc("PUT /api/v1/orbits/{orbitID}/flows/{flowID}/public", s.authed(s.setFlowPublic))
	}

	// The public page of any published app. The page tells visitors apart by
	// a random id: a cookie, or a header for pages inside another site's
	// frame, where browsers drop third-party cookies.
	const p = "/api/v1/public/{code}"
	api.HandleFunc("GET "+p, s.page(s.pageInfo))
	api.HandleFunc("POST "+p+"/chat", s.page(s.pageChat))
	api.HandleFunc("POST "+p+"/run", s.page(s.pageRun))
	api.HandleFunc("POST "+p+"/runs/{runID}/stop", s.page(s.pageStop))
	api.HandleFunc("GET "+p+"/conversations", s.page(s.pageConversations))
	api.HandleFunc("GET "+p+"/conversations/{convID}/messages", s.page(s.pageMessages))
	api.HandleFunc("DELETE "+p+"/conversations/{convID}", s.page(s.pageDeleteConversation))
	api.HandleFunc("POST "+p+"/feedback", s.page(s.pageFeedback))
	api.HandleFunc("POST "+p+"/messages/{messageID}/follow-ups", s.page(s.pageFollowUps))
	api.HandleFunc("POST "+p+"/tts", s.page(s.pageSpeak))
	api.HandleFunc("POST "+p+"/stt", s.page(s.pageTranscribe))
}

func (s *Server) launchError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, launch.ErrMembersOnly) {
		writeError(w, http.StatusUnauthorized, "members_only", "sign in with an account of this orbit to open the page")
		return
	}
	s.flowError(w, r, err)
}

// ---- console: site settings, annotations, insights ----

func (s *Server) getSite(w http.ResponseWriter, r *http.Request) {
	x, err := s.d.Launch.Site(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("appID"))
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, x)
}

func (s *Server) putSite(w http.ResponseWriter, r *http.Request) {
	var in launch.Site
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	x, err := s.d.Launch.SaveSite(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("appID"), in)
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, x)
}

func (s *Server) listAnnotations(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Launch.Annotations(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("appID"), r.URL.Query().Get("q"))
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

type annotationBody struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

func (s *Server) createAnnotation(w http.ResponseWriter, r *http.Request) {
	var in annotationBody
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	a, err := s.d.Launch.CreateAnnotation(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("appID"), in.Question, in.Answer)
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, a)
}

func (s *Server) updateAnnotation(w http.ResponseWriter, r *http.Request) {
	var in annotationBody
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	err := s.d.Launch.UpdateAnnotation(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("appID"), r.PathValue("annotationID"), in.Question, in.Answer)
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteAnnotation(w http.ResponseWriter, r *http.Request) {
	err := s.d.Launch.DeleteAnnotation(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("appID"), r.PathValue("annotationID"))
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type feedbackBody struct {
	TargetID string `json:"target_id"`
	Rating   int    `json:"rating"`
	Comment  string `json:"comment"`
}

func (s *Server) memberFeedback(w http.ResponseWriter, r *http.Request) {
	var in feedbackBody
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	err := s.d.Launch.RateAsMember(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("appID"), in.TargetID, in.Rating, in.Comment)
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func queryInt(r *http.Request, name string) int {
	n, _ := strconv.Atoi(r.URL.Query().Get(name))
	return n
}

func (s *Server) insightStats(w http.ResponseWriter, r *http.Request) {
	st, err := s.d.Launch.Stats(r.Context(), r.PathValue("orbitID"), accountID(r), r.URL.Query().Get("app"), queryInt(r, "days"), queryInt(r, "tz"))
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func logFilter(r *http.Request) launch.LogFilter {
	q := r.URL.Query()
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	return launch.LogFilter{AppID: q.Get("app"), Source: q.Get("source"), Rating: q.Get("rating"), Status: q.Get("status"),
		Moderated: q.Get("moderated") == "1", Query: q.Get("q"), Before: before, BeforeID: q.Get("before_id"), Limit: queryInt(r, "limit")}
}

func (s *Server) insightLogs(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Launch.Logs(r.Context(), r.PathValue("orbitID"), accountID(r), logFilter(r))
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	out := map[string]any{"data": list}
	// Days whose records were moved to the archive are not empty: say so, so the
	// console can point to the archive.
	if a, err := s.d.Launch.Archived(r.Context(), r.PathValue("orbitID"), accountID(r), r.URL.Query().Get("app")); err == nil && a != nil {
		out["archived"] = a
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) insightConversation(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Launch.Conversation(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("convID"))
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	if len(list) > 0 && !s.appVisible(r, list[0].AppID) {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) insightExport(w http.ResponseWriter, r *http.Request) {
	format := r.URL.Query().Get("format")
	ext, ctype := "csv", "text/csv; charset=utf-8"
	if format == "jsonl" {
		ext, ctype = "jsonl", "application/x-ndjson"
	}
	// Export needs an editor: check before anything is written.
	if err := s.d.Launch.RequireEditor(r.Context(), r.PathValue("orbitID"), accountID(r)); err != nil {
		s.launchError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="mercury-logs-%s.%s"`, time.Now().UTC().Format("2006-01-02"), ext))
	w.Header().Set("Cache-Control", "no-store")
	err := s.d.Launch.Export(r.Context(), r.PathValue("orbitID"), accountID(r), logFilter(r), queryInt(r, "days"), format, w)
	if err != nil {
		s.d.Log.Warn("insights export", "err", err)
	}
}

func (s *Server) getRetention(w http.ResponseWriter, r *http.Request) {
	days, err := s.d.Launch.Retention(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "choices": launch.RetentionDays})
}

func (s *Server) putRetention(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Days int `json:"days"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if err := s.d.Launch.SetRetention(r.Context(), r.PathValue("orbitID"), accountID(r), in.Days); err != nil {
		s.launchError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": in.Days, "choices": launch.RetentionDays})
}

func (s *Server) setFlowPublic(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled bool `json:"enabled"`
		NewLink bool `json:"new_link"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	wasOn := false
	if cur, err := s.d.Flows.Get(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID")); err == nil {
		wasOn = cur.Public.Enabled
	}
	if in.Enabled && !wasOn && !s.planGate(w, r, r.PathValue("orbitID"), billing.LimitPublicPages, 1) {
		return
	}
	f, err := s.d.Flows.SetPublicLink(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"), in.Enabled, in.NewLink)
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	action := "app.unpublish"
	if in.Enabled {
		action = "app.publish"
	}
	s.audit(r, r.PathValue("orbitID"), action, r.PathValue("flowID"), map[string]any{"kind": "flow", "new_link": in.NewLink})
	writeJSON(w, http.StatusOK, f)
}

// ---- the public page ----

// visitor is someone on a public page.
type visitor struct {
	page *launch.Page
	id   string // random visitor id (what the browser keeps), or "m-<account>" for a signed-in member
	code string
	// name is what is stored and shown for the visitor: a pseudonym made for
	// this app alone, so the same browser is a different person to every app
	// and an orbit's members cannot learn an id that works anywhere else.
	name string
}

// user is how conversations and runs name the visitor.
func (v visitor) user() string { return "v:" + v.name }

func (v visitor) studio() studio.Visitor { return studio.PublicVisitor(v.code, v.name) }

// pseudonym derives the stored name of a visitor for one app:
// base64url(HMAC-SHA256(server key, appID ":" visitorID))[:22].
func (s *Server) pseudonym(appID, visitorID string) string {
	m := hmac.New(sha256.New, s.visitorKey)
	m.Write([]byte(appID + ":" + visitorID))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))[:22]
}

type pageHandler func(w http.ResponseWriter, r *http.Request, v visitor)

const visitorHeader = "X-Mercury-Visitor"

func validVisitorID(id string) bool {
	if len(id) != 22 {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(id)
	return err == nil
}

// page resolves the app behind a public link, lets members-only pages in
// only for orbit members, and names the visitor.
func (s *Server) page(h pageHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limited := func() {
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many messages, try again in a minute")
		}
		if r.Method == http.MethodPost && !s.appLimit.allow("ip:"+s.clientIP(r)) {
			limited()
			return
		}
		code := r.PathValue("code")
		p, err := s.d.Launch.Resolve(r.Context(), code)
		if err != nil {
			s.launchError(w, r, err)
			return
		}
		account := ""
		if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && token != "" {
			account, _, _ = s.d.Identity.CheckAccess(r.Context(), token)
		}
		if err := s.d.Launch.Admit(r.Context(), p, account); err != nil {
			s.launchError(w, r, err)
			return
		}
		v := visitor{page: p, code: code}
		switch {
		case p.Site.Access == "members":
			v.id = "m-" + account
		case validVisitorID(r.Header.Get(visitorHeader)):
			v.id = r.Header.Get(visitorHeader)
		default:
			if c, err := r.Cookie(visitorCookie); err == nil && validVisitorID(c.Value) {
				v.id = c.Value
			} else {
				b := make([]byte, 16)
				_, _ = rand.Read(b)
				v.id = base64.RawURLEncoding.EncodeToString(b)
				http.SetCookie(w, &http.Cookie{Name: visitorCookie, Value: v.id, Path: "/api/v1/public/", //nolint:gosec // Secure follows the deployment's TLS setting (plain HTTP only for local development)
					MaxAge: int((365 * 24 * time.Hour).Seconds()), HttpOnly: true, Secure: s.d.Secure, SameSite: http.SameSiteLaxMode})
			}
			w.Header().Set(visitorHeader, v.id)
		}
		if p.Site.Access == "members" {
			v.name = v.id
		} else {
			v.name = s.pseudonym(p.ID, v.id)
		}
		// One visitor cannot use up the page's share of an address.
		if r.Method == http.MethodPost && !s.appLimit.allow("vis:"+p.ID+":"+v.name) {
			limited()
			return
		}
		h(w, r, v)
	}
}

// pageInfo is everything the page needs to draw itself.
func (s *Server) pageInfo(w http.ResponseWriter, r *http.Request, v visitor) {
	voice := v.page.Site.Voice
	out := map[string]any{"kind": v.page.Kind, "name": v.page.Name, "site": v.page.Site.Public(),
		"voice": map[string]bool{"tts": voice.TTS != nil, "stt": voice.STT != nil},
		"brand": s.brandFor(r, v.page.OrbitID, branding.App{Accent: v.page.Site.Accent, Icon: v.page.Site.Icon, ShowLabel: v.page.Site.Branding})}
	if v.page.Kind == launch.KindAssistant {
		app, err := s.d.Studio.AppInfo(r.Context(), v.studio())
		if err != nil {
			s.launchError(w, r, err)
			return
		}
		out["greeting"], out["variables"], out["variable_specs"] = app.Greeting, app.Variables, app.VariableSpecs
		// A text generator has a form and one answer instead of a chat.
		out["mode"] = app.Mode
		if app.Mode == "completion" {
			out["main_variable"] = app.MainVariable
			out["batch_limit"] = studio.MaxBatchRows
		}
	} else {
		form, err := s.d.Flows.LiveForm(r.Context(), v.page.OrbitID, v.page.ID)
		if err != nil {
			s.launchError(w, r, err)
			return
		}
		out["inputs"] = form.Inputs
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) pageChat(w http.ResponseWriter, r *http.Request, v visitor) {
	if v.page.Kind != launch.KindAssistant {
		writeError(w, http.StatusNotFound, "not_found", "this page runs a flow: use /run")
		return
	}
	s.appChat(w, r, v.studio())
}

// pageRun runs a published flow for the visitor. Node events carry only
// which step is working: inputs and outputs of inner steps stay private.
func (s *Server) pageRun(w http.ResponseWriter, r *http.Request, v visitor) {
	if v.page.Kind == launch.KindAssistant {
		writeError(w, http.StatusNotFound, "not_found", "this page is a chat: use /chat")
		return
	}
	var in struct {
		Inputs         map[string]any `json:"inputs"`
		Query          string         `json:"query"`
		ConversationID string         `json:"conversation_id"`
		Stream         *bool          `json:"stream"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	run := func(onStart func(string, string) error, onEvent func(flow.Event)) (*flow.RunResult, error) {
		quiet := func(e flow.Event) {
			if onEvent == nil {
				return
			}
			if e.Node != nil {
				n := *e.Node
				n.Inputs, n.Outputs, n.Logs, n.Error = nil, nil, "", ""
				n.TokensIn, n.TokensOut = 0, 0
				e.Node = &n
			}
			onEvent(e)
		}
		res, err := s.d.Flows.RunAsApp(r.Context(), v.page.OrbitID, v.page.ID, "web", v.user(),
			flow.RunInput{Inputs: in.Inputs, Query: in.Query, ConversationID: in.ConversationID}, onStart, quiet)
		if res != nil {
			res.ErrorNode = ""
			// A wait's link answers it: the visitor who started the run is
			// not the person asked.
			for i := range res.Waits {
				res.Waits[i].Link = ""
			}
		}
		return res, err
	}
	if in.Stream == nil || *in.Stream {
		s.streamRun(w, r, run)
		return
	}
	res, err := run(func(string, string) error { return nil }, nil)
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, flowPayload(r, res))
}

func (s *Server) pageStop(w http.ResponseWriter, r *http.Request, v visitor) {
	if err := s.d.Flows.StopAsApp(v.page.ID, v.user(), r.PathValue("runID")); err != nil {
		s.launchError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) pageConversations(w http.ResponseWriter, r *http.Request, v visitor) {
	switch v.page.Kind {
	case launch.KindAssistant:
		s.appConversations(w, r, v.studio())
	case launch.KindChatFlow:
		list, err := s.d.Flows.AppConversations(r.Context(), v.page.ID, v.user())
		if err != nil {
			s.launchError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": list})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"data": []any{}})
	}
}

func (s *Server) pageMessages(w http.ResponseWriter, r *http.Request, v visitor) {
	if v.page.Kind == launch.KindAssistant {
		s.appMessages(w, r, v.studio())
		return
	}
	list, err := s.d.Flows.AppMessages(r.Context(), v.page.ID, v.user(), r.PathValue("convID"))
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) pageDeleteConversation(w http.ResponseWriter, r *http.Request, v visitor) {
	if v.page.Kind == launch.KindAssistant {
		s.appDeleteConversation(w, r, v.studio())
		return
	}
	if err := s.d.Flows.AppDeleteConversation(r.Context(), v.page.ID, v.user(), r.PathValue("convID")); err != nil {
		s.launchError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) pageFeedback(w http.ResponseWriter, r *http.Request, v visitor) {
	var in feedbackBody
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if err := s.d.Launch.Rate(r.Context(), v.page, v.user(), in.TargetID, in.Rating, in.Comment); err != nil {
		s.launchError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) pageFollowUps(w http.ResponseWriter, r *http.Request, v visitor) {
	if v.page.Kind != launch.KindAssistant || !v.page.Site.FollowUps {
		writeError(w, http.StatusNotFound, "not_found", "follow-up questions are off for this page")
		return
	}
	list, err := s.d.Studio.FollowUps(r.Context(), v.studio(), r.PathValue("messageID"))
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

// publicRunResult is a finished flow run as a visitor of a public page sees
// it: what the orbit pays for it stays with the orbit.
type publicRunResult struct {
	RunID          string          `json:"run_id"`
	ConversationID string          `json:"conversation_id,omitempty"`
	Status         string          `json:"status"`
	Outputs        map[string]any  `json:"outputs"`
	Answer         string          `json:"answer,omitempty"`
	Error          string          `json:"error,omitempty"`
	ErrorCode      string          `json:"error_code,omitempty"`
	Steps          int             `json:"steps"`
	ElapsedMS      int64           `json:"elapsed_ms"`
	Waits          []flow.WaitInfo `json:"waits,omitempty"`
}

// flowPayload shapes a finished run for the route it answers: the whole
// result in the console and for API keys, the visitor's part on a public page.
func flowPayload(r *http.Request, res *flow.RunResult) any {
	if res == nil || r.PathValue("code") == "" {
		return res
	}
	return publicRunResult{RunID: res.RunID, ConversationID: res.ConversationID, Status: res.Status, Outputs: res.Outputs,
		Answer: res.Answer, Error: res.Error, ErrorCode: res.ErrorCode, Steps: res.Steps, ElapsedMS: res.ElapsedMS, Waits: res.Waits}
}
