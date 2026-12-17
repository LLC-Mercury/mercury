package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"mercury/internal/billing"
	"mercury/internal/llm"
	"mercury/internal/studio"
	"mercury/internal/varspec"
)

func (s *Server) registerStudio(api routeMux) {
	api.HandleFunc("GET /api/v1/providers/catalog", s.authed(s.providerCatalog))
	api.HandleFunc("GET /api/v1/orbits/{orbitID}/providers", s.authed(s.listProviders))
	api.HandleFunc("POST /api/v1/orbits/{orbitID}/providers", s.authed(s.addProvider))
	api.HandleFunc("DELETE /api/v1/orbits/{orbitID}/providers/{credID}", s.authed(s.deleteProvider))
	api.HandleFunc("GET /api/v1/orbits/{orbitID}/providers/{credID}/models", s.authed(s.providerModels))
	api.HandleFunc("GET /api/v1/orbits/{orbitID}/assistants", s.authed(s.listAssistants))
	api.HandleFunc("POST /api/v1/orbits/{orbitID}/assistants", s.authed(s.createAssistant))
	api.HandleFunc("GET /api/v1/orbits/{orbitID}/assistants/{assistantID}", s.authed(s.getAssistant))
	api.HandleFunc("PUT /api/v1/orbits/{orbitID}/assistants/{assistantID}", s.authed(s.updateAssistant))
	api.HandleFunc("DELETE /api/v1/orbits/{orbitID}/assistants/{assistantID}", s.authed(s.deleteAssistant))
	api.HandleFunc("GET /api/v1/orbits/{orbitID}/assistants/{assistantID}/conversations", s.authed(s.listConversations))
	api.HandleFunc("GET /api/v1/orbits/{orbitID}/assistants/{assistantID}/conversations/{convID}/messages", s.authed(s.listMessages))
	api.HandleFunc("DELETE /api/v1/orbits/{orbitID}/assistants/{assistantID}/conversations/{convID}", s.authed(s.deleteConversation))
	api.HandleFunc("POST /api/v1/orbits/{orbitID}/assistants/{assistantID}/chat", s.authed(s.chat))
	api.HandleFunc("POST /api/v1/orbits/{orbitID}/assistants/{assistantID}/compare", s.authed(s.compare))
	api.HandleFunc("GET /api/v1/orbits/{orbitID}/settings", s.authed(s.getSettings))
	api.HandleFunc("PUT /api/v1/orbits/{orbitID}/settings", s.authed(s.putSettings))
	s.registerPublish(api)
	s.registerAgents(api)
	s.registerCompletion(api)
	s.registerSpend(api)
}

// studioError adds the studio's own errors on top of the identity mapping.
func (s *Server) studioError(w http.ResponseWriter, r *http.Request, err error) {
	var pf *studio.ProviderFailure
	var vf *varspec.Error
	switch {
	case s.writePlanLimit(w, r, err):
	case errors.As(err, &vf):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]apiError{"error": {Code: vf.Code, Field: vf.Field, Message: vf.Field + " " + vf.Reason}})
	case errors.As(err, &pf):
		status := http.StatusBadGateway
		switch pf.Code {
		case "provider_key_invalid", "egress_blocked", "provider_no_funds", "provider_tls_untrusted":
			status = http.StatusUnprocessableEntity
		case "provider_rate_limited":
			status = http.StatusTooManyRequests
		}
		writeError(w, status, pf.Code, s.providerDetail(r, pf))
	case errors.Is(err, studio.ErrNotConfigured):
		writeError(w, http.StatusConflict, "assistant_not_configured", "choose a provider and a model for this assistant first")
	case errors.Is(err, studio.ErrLocalOnly):
		writeError(w, http.StatusConflict, "local_only", "this orbit only allows providers in the local network")
	case errors.Is(err, studio.ErrTooLong):
		writeError(w, http.StatusRequestEntityTooLarge, "text_too_long", "the text is too long to read aloud (4000 characters at most)")
	case errors.Is(err, studio.ErrNoAudioModel):
		writeError(w, http.StatusUnprocessableEntity, "provider_no_audio", "this provider has no speech models")
	case errors.Is(err, studio.ErrSpendLimit):
		writeError(w, http.StatusPaymentRequired, "spend_limit_reached", "the orbit has reached its monthly spend limit")
	case errors.Is(err, studio.ErrStepLimit):
		writeError(w, http.StatusUnprocessableEntity, "agent_step_limit", err.Error())
	case errors.Is(err, studio.ErrNotPublished):
		writeError(w, http.StatusConflict, "assistant_not_published", "publish the assistant first")
	case errors.Is(err, studio.ErrNothingToResume):
		writeError(w, http.StatusConflict, "nothing_to_resume", "only a stopped or interrupted batch with rows left can be resumed")
	case errors.Is(err, studio.ErrBatchBusy):
		writeError(w, http.StatusConflict, "batch_running", "a batch is already running: wait for it or stop it first")
	case errors.Is(err, studio.ErrBadAPIKey):
		writeError(w, http.StatusUnauthorized, "invalid_api_key", "the API key is invalid or revoked")
	default:
		s.identityError(w, r, err)
	}
}

// publishOrbit sends an orbit event; Publish encodes data itself, so bytes
// here would reach the console as a base64 string.
func (s *Server) publishOrbit(orbitID, typ string, data any) {
	s.d.Bus.Publish("orbit:"+orbitID, typ, data)
}

func (s *Server) providerCatalog(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"data": llm.Catalog})
}

func (s *Server) listProviders(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Studio.ListCredentials(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) addProvider(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind    llm.Kind          `json:"kind"`
		Name    string            `json:"name"`
		BaseURL string            `json:"base_url"`
		APIKey  string            `json:"api_key"`
		Options map[string]string `json:"options"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	c, models, err := s.d.Studio.AddCredential(r.Context(), orbitID, accountID(r),
		studio.CredentialInput{Kind: in.Kind, Name: in.Name, BaseURL: in.BaseURL, APIKey: in.APIKey, Options: in.Options})
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	s.audit(r, orbitID, "provider.add", c.ID, map[string]any{"kind": c.Kind, "name": c.Name})
	s.publishOrbit(orbitID, "provider.added", map[string]string{"id": c.ID})
	writeJSON(w, http.StatusCreated, map[string]any{"provider": c, "models": models})
}

func (s *Server) deleteProvider(w http.ResponseWriter, r *http.Request) {
	orbitID, credID := r.PathValue("orbitID"), r.PathValue("credID")
	if err := s.d.Studio.DeleteCredential(r.Context(), orbitID, accountID(r), credID); err != nil {
		s.studioError(w, r, err)
		return
	}
	s.audit(r, orbitID, "provider.remove", credID, nil)
	s.publishOrbit(orbitID, "provider.removed", map[string]string{"id": credID})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) providerModels(w http.ResponseWriter, r *http.Request) {
	models, err := s.d.Studio.Models(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("credID"), r.URL.Query().Get("fresh") == "1")
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": models})
}

func (s *Server) listAssistants(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Studio.ListAssistants(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	// ?kind=assistant, ?kind=agent or ?kind=completion (a text generator)
	// narrows the list; without it, all come back.
	if k := r.URL.Query().Get("kind"); k == "assistant" || k == studio.KindAgent || k == studio.KindCompletion {
		list = studio.FilterKind(list, k)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) createAssistant(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	if !s.planGate(w, r, orbitID, billing.LimitAssistants, 1) {
		return
	}
	a, err := s.d.Studio.CreateAssistant(r.Context(), orbitID, accountID(r), in.Name)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "assistant.created", map[string]string{"id": a.ID})
	writeJSON(w, http.StatusCreated, a)
}

func (s *Server) getAssistant(w http.ResponseWriter, r *http.Request) {
	a, err := s.d.Studio.GetAssistant(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) updateAssistant(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name   string        `json:"name"`
		Config studio.Config `json:"config"`
	}
	in.Config = studio.NewConfig()
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	if len(in.Config.Knowledge.Libraries) > 0 {
		// A role limited to chosen libraries may not add one outside its list.
		var before []string
		if cur, err := s.d.Studio.GetAssistant(r.Context(), orbitID, accountID(r), r.PathValue("assistantID")); err == nil {
			before = cur.Config.Knowledge.Libraries
		}
		if !s.roleRefsAllowed(r, in.Config.Knowledge.Libraries, nil, before, nil) {
			writeError(w, http.StatusForbidden, "role_forbids", "your role does not reach one of the chosen libraries")
			return
		}
	}
	a, err := s.d.Studio.UpdateAssistant(r.Context(), orbitID, accountID(r), r.PathValue("assistantID"), in.Name, in.Config)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "assistant.updated", map[string]string{"id": a.ID})
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) deleteAssistant(w http.ResponseWriter, r *http.Request) {
	orbitID, id := r.PathValue("orbitID"), r.PathValue("assistantID")
	if err := s.d.Studio.DeleteAssistant(r.Context(), orbitID, accountID(r), id); err != nil {
		s.studioError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "assistant.deleted", map[string]string{"id": id})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listConversations(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Studio.ListConversations(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) listMessages(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Studio.Messages(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), r.PathValue("convID"))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) deleteConversation(w http.ResponseWriter, r *http.Request) {
	err := s.d.Studio.DeleteConversation(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), r.PathValue("convID"))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// chat streams one assistant turn as Server-Sent Events:
//
//	event: start        {"conversation_id", "message_id"}
//	event: message      {"delta": "..."}            (repeated)
//	event: message_end  {"conversation_id", "message_id", "status", "usage", "latency_ms"}
//	event: error        {"code", "message"}
//
// Comment lines (": ping") keep the connection open while the model thinks.
// Closing the connection stops generation; the partial answer is kept.
// Problems found before generation starts are ordinary JSON errors.
func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	var in chatRequest
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	s.streamChat(w, r, func(onStart func(string, string) error, onDelta func(string) error, onStep func(studio.Step) error) (*studio.ChatResult, error) {
		turn := in.input()
		turn.OnStep = onStep
		return s.d.Studio.Chat(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), turn, onStart, onDelta)
	})
}

// compare answers with another model using the assistant's draft setup, for
// side-by-side comparison. Same stream as chat; nothing is stored as a conversation.
func (s *Server) compare(w http.ResponseWriter, r *http.Request) {
	var in struct {
		CredentialID string            `json:"credential_id"`
		Model        string            `json:"model"`
		Query        string            `json:"query"`
		Inputs       map[string]string `json:"inputs"`
		History      []llm.Message     `json:"history"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	s.streamChat(w, r, func(onStart func(string, string) error, onDelta func(string) error, _ func(studio.Step) error) (*studio.ChatResult, error) {
		return s.d.Studio.Compare(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"),
			studio.CompareInput{CredentialID: in.CredentialID, Model: in.Model, Query: in.Query, Inputs: in.Inputs, History: in.History},
			onStart, onDelta)
	})
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	st, err := s.d.Studio.GetSettings(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var in studio.Settings
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	st, err := s.d.Studio.UpdateSettings(r.Context(), orbitID, accountID(r), in)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "settings.updated", st)
	writeJSON(w, http.StatusOK, st)
}

type chatRequest struct {
	ConversationID string            `json:"conversation_id"`
	Query          string            `json:"query"`
	Inputs         map[string]string `json:"inputs"`
}

func (c chatRequest) input() studio.ChatInput {
	return studio.ChatInput{ConversationID: c.ConversationID, Query: c.Query, Inputs: c.Inputs}
}

type chatRunner func(onStart func(conversationID, messageID string) error, onDelta func(string) error, onStep func(studio.Step) error) (*studio.ChatResult, error)

// streamChat runs one turn and writes it as Server-Sent Events.
func (s *Server) streamChat(w http.ResponseWriter, r *http.Request, run chatRunner) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal", "streaming unsupported")
		return
	}

	var mu sync.Mutex
	started := false
	send := func(event string, data any) error {
		b, _ := json.Marshal(data)
		mu.Lock()
		defer mu.Unlock()
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}
	stopPing := make(chan struct{})
	defer close(stopPing)

	onStart := func(convID, msgID string) error {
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
					_, _ = fmt.Fprint(w, ": ping\n\n")
					flusher.Flush()
					mu.Unlock()
				}
			}
		}()
		return send("start", map[string]string{"conversation_id": convID, "message_id": msgID})
	}
	onDelta := func(d string) error { return send("message", map[string]string{"delta": d}) }
	// A step event: a thought ends the text streamed so far (it was not the
	// answer); a tool step comes as running, then again when it finishes.
	onStep := func(st studio.Step) error { return send("step", st) }

	res, err := run(onStart, onDelta, onStep)
	if !started {
		s.studioError(w, r, err)
		return
	}
	if err != nil {
		var pf *studio.ProviderFailure
		pl, isPlan := planLimitEvent(r, err)
		switch {
		case isPlan:
			_ = send("error", pl)
		case errors.As(err, &pf):
			_ = send("error", map[string]string{"code": pf.Code, "message": s.providerDetail(r, pf)})
		case errors.Is(err, studio.ErrStepLimit):
			_ = send("error", map[string]string{"code": "agent_step_limit", "message": err.Error()})
		case errors.Is(err, studio.ErrSpendLimit):
			_ = send("error", map[string]string{"code": "spend_limit_reached", "message": err.Error()})
		default:
			s.d.Log.Error("chat failed", "err", err)
			_ = send("error", map[string]string{"code": "internal", "message": "internal error"})
		}
	}
	if res != nil && r.Context().Err() == nil {
		res.Answer = "" // already streamed
		_ = send("message_end", chatPayload(r, res))
	}
}

// providerDetail is what a caller is told about a provider failure. The
// provider's own text may name keys, hosts or accounts: visitors of a public
// page get a fixed sentence, and the detail goes to the log.
func (s *Server) providerDetail(r *http.Request, pf *studio.ProviderFailure) string {
	if r.PathValue("code") == "" {
		return pf.Detail
	}
	s.d.Log.Warn("provider failure on a public page", "code", pf.Code, "detail", pf.Detail)
	if pf.Code == "provider_rate_limited" {
		return "the model provider is busy, try again in a minute"
	}
	return "the model provider could not answer, try again later"
}

// publicChatResult is a finished turn as a visitor of a public page sees it:
// what the orbit pays and which model answered stay with the orbit.
type publicChatResult struct {
	ConversationID string            `json:"conversation_id"`
	MessageID      string            `json:"message_id"`
	Status         string            `json:"status"`
	Answer         string            `json:"answer,omitempty"`
	LatencyMS      int64             `json:"latency_ms"`
	Citations      []studio.Citation `json:"citations,omitempty"`
	Steps          []studio.Step     `json:"steps,omitempty"`
	Annotated      bool              `json:"annotated,omitempty"`
}

// chatPayload shapes a finished turn for the route it answers: the whole
// result in the console and for API keys, the visitor's part on a public page.
func chatPayload(r *http.Request, res *studio.ChatResult) any {
	if r.PathValue("code") == "" {
		return res
	}
	return publicChatResult{ConversationID: res.ConversationID, MessageID: res.MessageID, Status: res.Status, Answer: res.Answer,
		LatencyMS: res.LatencyMS, Citations: res.Citations, Steps: res.Steps, Annotated: res.Annotated}
}
