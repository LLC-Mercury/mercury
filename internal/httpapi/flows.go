package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mercury/internal/identity"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"mercury/internal/billing"
	"mercury/internal/flow"
)

func (s *Server) flowRoutes(api routeMux) {
	base := "/api/v1/orbits/{orbitID}/flows"
	one := base + "/{flowID}"
	api.HandleFunc("GET "+base, s.authed(s.listFlows))
	api.HandleFunc("POST "+base, s.authed(s.createFlow))
	api.HandleFunc("POST "+base+"/validate", s.authed(s.validateFlow))
	api.HandleFunc("GET "+one, s.authed(s.getFlow))
	api.HandleFunc("PATCH "+one, s.authed(s.saveFlow))
	api.HandleFunc("DELETE "+one, s.authed(s.deleteFlow))
	api.HandleFunc("POST "+one+"/publish", s.authed(s.publishFlow))
	api.HandleFunc("GET "+one+"/versions", s.authed(s.flowVersions))
	api.HandleFunc("GET "+one+"/versions/{versionID}", s.authed(s.flowVersion))
	api.HandleFunc("POST "+one+"/nodes/{nodeID}/run", s.authed(s.runFlowStep))
	api.HandleFunc("POST "+one+"/versions/{versionID}/restore", s.authed(s.restoreFlow))
	api.HandleFunc("POST "+one+"/run", s.authed(s.runFlow))
	api.HandleFunc("GET "+one+"/runs", s.authed(s.flowRuns))
	api.HandleFunc("GET "+one+"/draft-run", s.authed(s.flowDraftRun))
	api.HandleFunc("GET "+one+"/runs/{runID}", s.authed(s.flowRun))
	api.HandleFunc("POST "+one+"/runs/{runID}/stop", s.authed(s.stopFlowRun))
	api.HandleFunc("GET "+one+"/runs/{runID}/nodes/{nodeRunID}/outputs", s.authed(s.flowNodeOutputs))
	api.HandleFunc("GET "+one+"/conversations", s.authed(s.flowConversations))
	api.HandleFunc("DELETE "+one+"/conversations/{conversationID}", s.authed(s.deleteFlowConversation))
	api.HandleFunc("GET "+one+"/api-keys", s.authed(s.flowKeys))
	api.HandleFunc("POST "+one+"/api-keys", s.authed(s.createFlowKey))
	api.HandleFunc("DELETE "+one+"/api-keys/{keyID}", s.authed(s.deleteFlowKey))

	// Service API: other programs run a flow's live version with its key.
	const v = "/api/v1/service/flows"
	api.HandleFunc("POST "+v+"/run", s.flowService(s.serviceRunFlow))
	api.HandleFunc("POST "+v+"/runs/{runID}/stop", s.flowService(s.serviceStopFlow))
}

func (s *Server) flowKeys(w http.ResponseWriter, r *http.Request) {
	// Key prefixes are for those who manage keys: editors and above.
	role, err := s.d.Identity.Role(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	if role == identity.RoleViewer {
		s.identityError(w, r, identity.ErrForbidden)
		return
	}
	list, err := s.d.Flows.Keys(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"))
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) createFlowKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if !s.planGate(w, r, r.PathValue("orbitID"), billing.LimitAPIKeys, 1) {
		return
	}
	k, secret, err := s.d.Flows.CreateKey(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"), in.Name)
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	s.audit(r, r.PathValue("orbitID"), "apikey.create", k.ID, map[string]any{"flow": r.PathValue("flowID")})
	writeJSON(w, http.StatusCreated, map[string]any{"key": k, "secret": secret})
}

func (s *Server) deleteFlowKey(w http.ResponseWriter, r *http.Request) {
	if err := s.d.Flows.DeleteKey(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"), r.PathValue("keyID")); err != nil {
		s.flowError(w, r, err)
		return
	}
	s.audit(r, r.PathValue("orbitID"), "apikey.revoke", r.PathValue("keyID"), map[string]any{"flow": r.PathValue("flowID")})
	w.WriteHeader(http.StatusNoContent)
}

// flowService checks for a flow key and its rate limit.
func (s *Server) flowService(h func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || !strings.HasPrefix(secret, flow.KeyPrefix) {
			writeError(w, http.StatusUnauthorized, "invalid_api_key", "send the flow's API key as Authorization: Bearer mf-...")
			return
		}
		if !s.keyAllowed(s.keyLimit, r, "key:", secret) {
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many requests for this key, try again in a minute")
			return
		}
		h(w, r, secret)
	}
}

// serviceRunFlow runs the live version. With stream (the default) the answer
// comes as Server-Sent Events like the console's; with "stream": false, as
// one JSON object once the run is over.
func (s *Server) serviceRunFlow(w http.ResponseWriter, r *http.Request, secret string) {
	var in struct {
		flow.RunInput
		User   string `json:"user"`
		Stream *bool  `json:"stream"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	run := func(onStart func(string, string) error, onEvent func(flow.Event)) (*flow.RunResult, error) {
		return s.d.Flows.RunWithKey(r.Context(), secret, in.User, in.RunInput, onStart, onEvent)
	}
	if in.Stream == nil || *in.Stream {
		s.streamRun(w, r, run)
		return
	}
	res, err := run(func(string, string) error { return nil }, nil)
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) serviceStopFlow(w http.ResponseWriter, r *http.Request, secret string) {
	if err := s.d.Flows.StopWithKey(r.Context(), secret, r.PathValue("runID")); err != nil {
		s.flowError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) flowError(w http.ResponseWriter, r *http.Request, err error) {
	var ce *flow.ConflictError
	var ie *flow.InvalidError
	switch {
	case errors.As(err, &ce):
		writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]any{
			"code": "flow_conflict", "message": err.Error(), "revision": ce.Revision}})
	case errors.As(err, &ie):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": map[string]any{
			"code": "flow_invalid", "message": "the flow has errors", "issues": ie.Issues}})
	case errors.Is(err, flow.ErrNotPublished):
		writeError(w, http.StatusConflict, "flow_not_published", "publish the flow first")
	case errors.Is(err, flow.ErrBadAPIKey):
		writeError(w, http.StatusUnauthorized, "invalid_api_key", "the API key is unknown or revoked")
	case errors.Is(err, flow.ErrBusy):
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusServiceUnavailable, "busy", err.Error())
	default:
		s.studioError(w, r, err)
	}
}

func (s *Server) listFlows(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Flows.List(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) createFlow(w http.ResponseWriter, r *http.Request) {
	var in flow.CreateInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	if !s.planGate(w, r, orbitID, billing.LimitAssistants, 1) {
		return
	}
	f, err := s.d.Flows.Create(r.Context(), orbitID, accountID(r), in)
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "flow.created", map[string]any{"id": f.ID})
	writeJSON(w, http.StatusCreated, f)
}

func (s *Server) getFlow(w http.ResponseWriter, r *http.Request) {
	f, err := s.d.Flows.Get(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"))
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, f)
}

func (s *Server) saveFlow(w http.ResponseWriter, r *http.Request) {
	var in flow.SaveInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	if libs, apps := graphRefs(in.Graph); len(libs)+len(apps) > 0 {
		// A role limited to chosen items may not point a step at one outside its lists.
		var bl, ba []string
		if cur, err := s.d.Flows.Get(r.Context(), orbitID, accountID(r), r.PathValue("flowID")); err == nil && cur.Graph != nil {
			if raw, err := json.Marshal(cur.Graph); err == nil {
				bl, ba = graphRefs(raw)
			}
		}
		if !s.roleRefsAllowed(r, libs, apps, bl, ba) {
			writeError(w, http.StatusForbidden, "role_forbids", "your role does not reach a library or app a step points at")
			return
		}
	}
	f, err := s.d.Flows.Save(r.Context(), orbitID, accountID(r), r.PathValue("flowID"), in)
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "flow.updated", map[string]any{"id": f.ID, "revision": f.Revision, "by": accountID(r)})
	s.collabSaved(r, f.ID, f.Revision)
	writeJSON(w, http.StatusOK, f)
}

func (s *Server) deleteFlow(w http.ResponseWriter, r *http.Request) {
	orbitID, id := r.PathValue("orbitID"), r.PathValue("flowID")
	if err := s.d.Flows.Delete(r.Context(), orbitID, accountID(r), id); err != nil {
		s.flowError(w, r, err)
		return
	}
	s.audit(r, orbitID, "flow.delete", id, nil)
	s.publishOrbit(orbitID, "flow.deleted", map[string]any{"id": id})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) validateFlow(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind  string          `json:"kind"`
		Graph json.RawMessage `json:"graph"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	issues, err := s.d.Flows.Validate(r.Context(), r.PathValue("orbitID"), accountID(r), in.Kind, in.Graph)
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"issues": issues})
}

func (s *Server) publishFlow(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Notes string `json:"notes"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &in); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
			return
		}
	}
	orbitID := r.PathValue("orbitID")
	f, err := s.d.Flows.Publish(r.Context(), orbitID, accountID(r), r.PathValue("flowID"), in.Notes)
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	s.audit(r, orbitID, "flow.publish", f.ID, map[string]any{"version": f.Live.Number})
	s.publishOrbit(orbitID, "flow.published", map[string]any{"id": f.ID, "version": f.Live.Number})
	writeJSON(w, http.StatusOK, f)
}

func (s *Server) flowVersions(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Flows.Versions(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"))
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) restoreFlow(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	// An old version may have steps pointing outside the member's role lists.
	if v, err := s.d.Flows.Version(r.Context(), orbitID, accountID(r), r.PathValue("flowID"), r.PathValue("versionID")); err == nil && v.Graph != nil {
		if raw, err := json.Marshal(v.Graph); err == nil {
			if libs, apps := graphRefs(raw); len(libs)+len(apps) > 0 {
				var bl, ba []string
				if cur, err := s.d.Flows.Get(r.Context(), orbitID, accountID(r), r.PathValue("flowID")); err == nil && cur.Graph != nil {
					if raw, err := json.Marshal(cur.Graph); err == nil {
						bl, ba = graphRefs(raw)
					}
				}
				if !s.roleRefsAllowed(r, libs, apps, bl, ba) {
					writeError(w, http.StatusForbidden, "role_forbids", "your role does not reach a library or app a step in this version points at")
					return
				}
			}
		}
	}
	f, err := s.d.Flows.Restore(r.Context(), orbitID, accountID(r), r.PathValue("flowID"), r.PathValue("versionID"))
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "flow.updated", map[string]any{"id": f.ID, "revision": f.Revision, "by": accountID(r)})
	s.collabSaved(r, f.ID, f.Revision)
	writeJSON(w, http.StatusOK, f)
}

func (s *Server) runFlow(w http.ResponseWriter, r *http.Request) {
	var in flow.RunInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	s.streamRun(w, r, func(onStart func(string, string) error, onEvent func(flow.Event)) (*flow.RunResult, error) {
		return s.d.Flows.Run(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"), in, onStart, onEvent)
	})
}

type flowRunner func(onStart func(runID, conversationID string) error, onEvent func(flow.Event)) (*flow.RunResult, error)

// streamRun runs a flow and writes it as Server-Sent Events: start, node
// (each node starting and finishing), message (answer text), done.
func (s *Server) streamRun(w http.ResponseWriter, r *http.Request, run flowRunner) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal", "streaming unsupported")
		return
	}
	var mu sync.Mutex
	started, broken := false, false
	send := func(event string, data any) {
		b, _ := json.Marshal(data)
		mu.Lock()
		defer mu.Unlock()
		if broken {
			return
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b); err != nil {
			broken = true // the run goes on; its result is saved
			return
		}
		flusher.Flush()
	}
	stopPing := make(chan struct{})
	defer close(stopPing)
	onStart := func(runID, convID string) error {
		h := w.Header()
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		started = true
		go func() {
			t := time.NewTicker(15 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-stopPing:
					return
				case <-t.C:
					mu.Lock()
					if !broken {
						_, _ = fmt.Fprint(w, ": ping\n\n")
						flusher.Flush()
					}
					mu.Unlock()
				}
			}
		}()
		send("start", map[string]string{"run_id": runID, "conversation_id": convID})
		return nil
	}
	onEvent := func(e flow.Event) {
		switch e.Type {
		case "node":
			send("node", e.Node)
		case "answer":
			send("message", map[string]string{"delta": e.Answer})
		}
	}
	res, err := run(onStart, onEvent)
	if !started {
		s.flowError(w, r, err)
		return
	}
	if err != nil {
		s.d.Log.Error("flow run failed", "err", err)
		send("error", map[string]string{"code": "internal", "message": "internal error"})
		return
	}
	send("done", flowPayload(r, res))
}

func (s *Server) flowRuns(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := s.d.Flows.Runs(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"),
		r.URL.Query().Get("conversation_id"), limit)
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

// flowDraftRun returns the caller's latest console test run of the draft, for
// the variable inspector: {"run": null} when there is none.
func (s *Server) flowDraftRun(w http.ResponseWriter, r *http.Request) {
	d, err := s.d.Flows.LatestDraftRun(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"))
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": d})
}

func (s *Server) flowRun(w http.ResponseWriter, r *http.Request) {
	d, err := s.d.Flows.RunTrace(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"), r.PathValue("runID"))
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// flowNodeOutputs streams the whole outputs of a step whose trace holds only
// a preview. ?download=1 asks the browser to save it.
func (s *Server) flowNodeOutputs(w http.ResponseWriter, r *http.Request) {
	f, err := s.d.Flows.OpenOutput(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"),
		r.PathValue("runID"), r.PathValue("nodeRunID"))
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	defer func() { _ = f.Close() }()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.FormatInt(f.Size, 10))
	if r.URL.Query().Get("download") != "" {
		w.Header().Set("Content-Disposition", `attachment; filename="step-`+r.PathValue("nodeRunID")+`.json"`)
	}
	_, _ = io.Copy(w, f)
}

func (s *Server) stopFlowRun(w http.ResponseWriter, r *http.Request) {
	if err := s.d.Flows.Stop(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"), r.PathValue("runID")); err != nil {
		s.flowError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) flowConversations(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Flows.Conversations(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"))
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) deleteFlowConversation(w http.ResponseWriter, r *http.Request) {
	err := s.d.Flows.DeleteConversation(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"), r.PathValue("conversationID"))
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
