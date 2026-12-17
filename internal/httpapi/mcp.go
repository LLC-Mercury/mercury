package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"mercury/internal/flow"
	"mercury/internal/identity"
	"mercury/internal/studio"
	"mercury/internal/varspec"
)

// The MCP server: a published assistant or flow becomes a tool for any MCP
// client (Claude, Cursor, an agent of your own). It speaks the streamable
// HTTP transport in its simplest form, one JSON response per request, and
// signs in with the app's Service API key.

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

var mcpVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

type mcpTool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func (s *Server) registerMCP(root *http.ServeMux) {
	root.HandleFunc("POST /mcp", s.mcp)
	root.HandleFunc("POST /mcp/{code}", s.mcpPublic)
	root.HandleFunc("GET /mcp/{code}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", "POST")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "this MCP server answers POST requests only")
	})
	root.HandleFunc("GET /mcp", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", "POST")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "this MCP server answers POST requests only")
	})
}

func (s *Server) mcp(w http.ResponseWriter, r *http.Request) {
	secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || (!strings.HasPrefix(secret, "mk-") && !strings.HasPrefix(secret, flow.KeyPrefix)) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="mercury"`)
		writeError(w, http.StatusUnauthorized, "invalid_api_key", "send an assistant (mk-...) or flow (mf-...) API key as Authorization: Bearer")
		return
	}
	if !s.keyAllowed(s.keyLimit, r, "key:", secret) {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many requests for this key, try again in a minute")
		return
	}
	// A key that does not exist or was revoked is refused for the transport,
	// like a missing one, not answered per method inside a 200.
	if _, err := s.mcpTool(r, secret); errors.Is(err, studio.ErrBadAPIKey) || errors.Is(err, flow.ErrBadAPIKey) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="mercury"`)
		writeError(w, http.StatusUnauthorized, "invalid_api_key", "the API key is invalid or revoked")
		return
	}
	s.serveMCP(w, r, mcpBackend{
		tool: func() (*mcpTool, error) { return s.mcpTool(r, secret) },
		call: func(args map[string]any) map[string]any { return s.mcpCall(r, secret, args) },
	})
}

// mcpBackend is the app behind one MCP endpoint: how it describes itself as
// a tool and how it runs. The API-key and public-link endpoints differ only here.
type mcpBackend struct {
	tool func() (*mcpTool, error)
	call func(args map[string]any) map[string]any
}

// serveMCP answers one JSON-RPC request.
func (s *Server) serveMCP(w http.ResponseWriter, r *http.Request, b mcpBackend) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "unreadable body")
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil || req.JSONRPC != "2.0" || req.Method == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"jsonrpc": "2.0", "id": nil, "error": rpcError{-32600, "send one JSON-RPC 2.0 request"}})
		return
	}
	if len(req.ID) == 0 { // a notification: nothing to answer
		w.WriteHeader(http.StatusAccepted)
		return
	}
	reply := func(result any, e *rpcError) {
		out := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		if e != nil {
			out["error"] = e
		} else {
			out["result"] = result
		}
		writeJSON(w, http.StatusOK, out)
	}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		version := mcpVersions[0]
		for _, v := range mcpVersions {
			if v == p.ProtocolVersion {
				version = v
			}
		}
		reply(map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "mercury", "title": "Mercury", "version": s.d.Version},
		}, nil)
	case "ping":
		reply(map[string]any{}, nil)
	case "tools/list":
		tool, err := b.tool()
		if err != nil {
			reply(nil, s.mcpError(err))
			return
		}
		reply(map[string]any{"tools": []mcpTool{*tool}}, nil)
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			reply(nil, &rpcError{-32602, "invalid params"})
			return
		}
		tool, err := b.tool()
		if err != nil {
			reply(nil, s.mcpError(err))
			return
		}
		if p.Name != tool.Name {
			reply(nil, &rpcError{-32602, "unknown tool " + p.Name})
			return
		}
		reply(b.call(p.Arguments), nil)
	default:
		reply(nil, &rpcError{-32601, "method not found: " + req.Method})
	}
}

func (s *Server) mcpError(err error) *rpcError {
	switch {
	case errors.Is(err, studio.ErrBadAPIKey), errors.Is(err, flow.ErrBadAPIKey):
		return &rpcError{-32001, "the API key is invalid or revoked"}
	case errors.Is(err, studio.ErrNotPublished), errors.Is(err, flow.ErrNotPublished), errors.Is(err, identity.ErrNotFound):
		return &rpcError{-32002, "the app has no published version"}
	}
	s.d.Log.Warn("mcp", "err", err)
	return &rpcError{-32603, "internal error"}
}

func (s *Server) mcpTool(r *http.Request, secret string) (*mcpTool, error) {
	if strings.HasPrefix(secret, "mk-") {
		app, err := s.d.Studio.AppInfo(r.Context(), studio.APIVisitor(secret, "mcp"))
		if err != nil {
			return nil, err
		}
		return assistantTool(app), nil
	}
	if s.d.Flows == nil {
		return nil, flow.ErrBadAPIKey
	}
	name, form, err := s.d.Flows.KeyForm(r.Context(), secret)
	if err != nil {
		return nil, err
	}
	return flowTool(name, form), nil
}

func assistantTool(app *studio.App) *mcpTool {
	if app.Mode == "completion" {
		return completionTool(app)
	}
	props := map[string]any{
		"query":           map[string]any{"type": "string", "description": "The message to the assistant."},
		"conversation_id": map[string]any{"type": "string", "description": "Continue an earlier conversation: the conversation_id from a previous answer."},
	}
	required := []string{"query"}
	if len(app.VariableSpecs) > 0 {
		vars := map[string]any{}
		need := []string{}
		for _, v := range app.VariableSpecs {
			p := map[string]any{"type": "string"}
			switch v.Kind() {
			case varspec.TypeNumber:
				p["type"] = "number"
			case varspec.TypeSelect:
				p["enum"] = v.Options
			}
			if v.Label != "" {
				p["description"] = v.Label
			}
			if v.Default != "" {
				p["default"] = v.Default
			}
			vars[v.Name] = p
			if v.Required && v.Default == "" {
				need = append(need, v.Name)
			}
		}
		in := map[string]any{"type": "object", "properties": vars, "description": "Values for the assistant's fields, used when a conversation starts (not needed when continuing one)."}
		if len(need) > 0 {
			in["required"] = need
		}
		props["inputs"] = in
	}
	return &mcpTool{Name: "ask", Title: app.Name, Description: "Ask the assistant «" + app.Name + "» a question and get its answer.",
		InputSchema: map[string]any{"type": "object", "properties": props, "required": required}}
}

func flowTool(name string, form *flow.AppForm) *mcpTool {
	props := map[string]any{}
	required := []string{}
	for _, f := range form.Inputs {
		p := map[string]any{"type": "string"}
		switch f.Type {
		case "number":
			p["type"] = "number"
		case "checkbox":
			p["type"] = "boolean"
		case "json":
			p = map[string]any{}
		case "select":
			p["enum"] = f.Options
		}
		if f.Label != "" {
			p["description"] = f.Label
		}
		props[f.Name] = p
		if f.Required {
			required = append(required, f.Name)
		}
	}
	if form.Kind == "chat" {
		props["query"] = map[string]any{"type": "string", "description": "The message to the chat flow."}
		props["conversation_id"] = map[string]any{"type": "string", "description": "Continue an earlier conversation."}
		required = append(required, "query")
	}
	return &mcpTool{Name: "run", Title: name, Description: "Run the flow «" + name + "» and get its result.",
		InputSchema: map[string]any{"type": "object", "properties": props, "required": required}}
}

func text(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// mcpCall runs the app; failures of the app itself come back as a tool
// result with isError, so the model can read and react to them.
func (s *Server) mcpCall(r *http.Request, secret string, args map[string]any) map[string]any {
	if strings.HasPrefix(secret, "mk-") {
		return s.mcpAsk(r, studio.APIVisitor(secret, "mcp"), args)
	}
	in := flowInput(args)
	res, err := s.d.Flows.RunWithKey(r.Context(), secret, "mcp", in, func(string, string) error { return nil }, nil)
	return flowResult(res, err)
}

func (s *Server) mcpAsk(r *http.Request, v studio.Visitor, args map[string]any) map[string]any {
	if app, err := s.d.Studio.AppInfo(r.Context(), v); err == nil && app.Mode == "completion" {
		return s.mcpGenerate(r, v, args)
	}
	inputs := map[string]string{}
	if m, ok := args["inputs"].(map[string]any); ok {
		for k, v := range m {
			switch x := v.(type) {
			case float64:
				inputs[k] = strconv.FormatFloat(x, 'f', -1, 64)
			default:
				inputs[k] = text(v)
			}
		}
	}
	res, err := s.d.Studio.AppChat(r.Context(), v,
		studio.ChatInput{Query: text(args["query"]), ConversationID: text(args["conversation_id"]), Inputs: inputs},
		func(string, string) error { return nil }, func(string) error { return nil })
	if err != nil {
		var vf *varspec.Error
		if errors.As(err, &vf) {
			out := mcpFail(vf.Error())
			out["structuredContent"] = map[string]any{"code": vf.Code, "field": vf.Field}
			return out
		}
		return mcpFail(err.Error())
	}
	return map[string]any{
		"content":           []map[string]any{{"type": "text", "text": res.Answer}},
		"structuredContent": map[string]any{"answer": res.Answer, "conversation_id": res.ConversationID},
	}
}

func mcpFail(msg string) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": msg}}, "isError": true}
}

func flowInput(args map[string]any) flow.RunInput {
	inputs := map[string]any{}
	for k, v := range args {
		if k != "query" && k != "conversation_id" {
			inputs[k] = v
		}
	}
	return flow.RunInput{Inputs: inputs, Query: text(args["query"]), ConversationID: text(args["conversation_id"])}
}

func flowResult(res *flow.RunResult, err error) map[string]any {
	fail := mcpFail
	if err != nil {
		return fail(err.Error())
	}
	if res.Status != "succeeded" {
		msg := res.Error
		if msg == "" {
			msg = "the run " + res.Status
		}
		return fail(msg)
	}
	out := res.Answer
	if out == "" {
		b, _ := json.MarshalIndent(res.Outputs, "", "  ")
		out = string(b)
	}
	structured := map[string]any{"outputs": res.Outputs}
	if res.ConversationID != "" {
		structured["conversation_id"] = res.ConversationID
	}
	return map[string]any{"content": []map[string]any{{"type": "text", "text": out}}, "structuredContent": structured}
}
