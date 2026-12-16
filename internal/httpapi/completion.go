package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"strconv"
	"strings"

	"mercury/internal/billing"
	"mercury/internal/filescan"
	"mercury/internal/studio"
	"mercury/internal/varspec"
)

// Text generators are assistants of kind "completion" (see studio/completion.go):
// they share the assistants' endpoints for settings, publishing, logs, keys and
// ratings. These routes add the list, the single-shot run, the batch runs of
// the public page and the Service API call.

func (s *Server) registerCompletion(api routeMux) {
	const o = "/api/v1/orbits/{orbitID}"
	api.HandleFunc("GET "+o+"/text-generators", s.authed(s.listTextGenerators))
	api.HandleFunc("POST "+o+"/text-generators", s.authed(s.createTextGenerator))
	api.HandleFunc("POST "+o+"/assistants/{assistantID}/completion", s.authed(s.consoleComplete))

	// The public page: a form, one answer, and batches of rows from a CSV.
	const p = "/api/v1/public/{code}/completion"
	api.HandleFunc("POST "+p, s.page(s.pageComplete))
	api.HandleFunc("GET "+p+"/template.csv", s.page(s.pageBatchTemplate))
	api.HandleFunc("GET "+p+"/batches", s.page(s.pageBatches))
	api.HandleFunc("POST "+p+"/batches", s.page(s.pageStartBatch))
	api.HandleFunc("GET "+p+"/batches/{batchID}", s.page(s.pageBatch))
	api.HandleFunc("GET "+p+"/batches/{batchID}/results.csv", s.page(s.pageBatchResults))
	api.HandleFunc("POST "+p+"/batches/{batchID}/stop", s.page(s.pageStopBatch))

	// The Service API: one run per call, with the assistant's API key.
	api.HandleFunc("POST /api/v1/service/completion", s.service(s.appComplete))
}

func (s *Server) listTextGenerators(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Studio.ListTextGenerators(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) createTextGenerator(w http.ResponseWriter, r *http.Request) {
	var in studio.TextGenInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	if !s.planGate(w, r, orbitID, billing.LimitAssistants, 1) {
		return
	}
	a, err := s.d.Studio.CreateTextGenerator(r.Context(), orbitID, accountID(r), in)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "assistant.created", map[string]string{"id": a.ID})
	writeJSON(w, http.StatusCreated, a)
}

// completionBody is one run: the form's values, optionally the answer to write
// another version of, and whether to stream (the default) or wait.
type completionBody struct {
	Inputs      map[string]any `json:"inputs"`
	VariationOf string         `json:"variation_of"`
	Stream      *bool          `json:"stream"`
	User        string         `json:"user"`
}

// stringInputs turns JSON values into the strings the form takes: numbers and
// booleans in their plain form, null as empty.
func stringInputs(in map[string]any) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		switch x := v.(type) {
		case nil:
		case string:
			out[k] = x
		case float64:
			out[k] = strconv.FormatFloat(x, 'f', -1, 64)
		case bool:
			out[k] = strconv.FormatBool(x)
		default:
			b, _ := json.Marshal(x)
			out[k] = string(b)
		}
	}
	return out
}

func (c completionBody) input() studio.ChatInput {
	return studio.ChatInput{Inputs: stringInputs(c.Inputs), VariationOf: c.VariationOf}
}

// runCompletion answers a run as a stream of events (as chat does) or, with
// "stream": false, as one JSON answer.
func (s *Server) runCompletion(w http.ResponseWriter, r *http.Request, stream *bool,
	run func(onStart func(string, string) error, onDelta func(string) error) (*studio.ChatResult, error)) {
	if stream == nil || *stream {
		s.streamChat(w, r, func(onStart func(string, string) error, onDelta func(string) error, _ func(studio.Step) error) (*studio.ChatResult, error) {
			return run(onStart, onDelta)
		})
		return
	}
	res, err := run(func(string, string) error { return nil }, func(string) error { return nil })
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, chatPayload(r, res))
}

func (s *Server) consoleComplete(w http.ResponseWriter, r *http.Request) {
	var in completionBody
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	s.runCompletion(w, r, in.Stream, func(onStart func(string, string) error, onDelta func(string) error) (*studio.ChatResult, error) {
		return s.d.Studio.Complete(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), in.input(), onStart, onDelta)
	})
}

func (s *Server) pageComplete(w http.ResponseWriter, r *http.Request, v visitor) {
	var in completionBody
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	s.runCompletion(w, r, in.Stream, func(onStart func(string, string) error, onDelta func(string) error) (*studio.ChatResult, error) {
		return s.d.Studio.AppComplete(r.Context(), v.studio(), in.input(), onStart, onDelta)
	})
}

// appComplete is the Service API call. The end user is named by "user" (body or
// query); a call that names none runs as "anonymous".
func (s *Server) appComplete(w http.ResponseWriter, r *http.Request, v studio.Visitor) {
	var in completionBody
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		user := in.User
		if user == "" {
			user = r.URL.Query().Get("user")
		}
		if user == "" {
			user = "anonymous"
		}
		v = studio.APIVisitor(secret, user)
	}
	s.runCompletion(w, r, in.Stream, func(onStart func(string, string) error, onDelta func(string) error) (*studio.ChatResult, error) {
		return s.d.Studio.AppComplete(r.Context(), v, in.input(), onStart, onDelta)
	})
}

// ---- batches (public page) ----

// batchSpecs reads the form of the page's text generator.
func (s *Server) batchSpecs(w http.ResponseWriter, r *http.Request, v visitor) ([]varspec.Spec, bool) {
	app, err := s.d.Studio.AppInfo(r.Context(), v.studio())
	if err != nil {
		s.studioError(w, r, err)
		return nil, false
	}
	if app.Mode != "completion" {
		writeError(w, http.StatusNotFound, "not_found", "this page is not a text generator")
		return nil, false
	}
	return app.VariableSpecs, true
}

func (s *Server) pageBatchTemplate(w http.ResponseWriter, r *http.Request, v visitor) {
	specs, ok := s.batchSpecs(w, r, v)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="template.csv"`)
	_, _ = w.Write([]byte(studio.BatchTemplateCSV(specs)))
}

func (s *Server) pageBatches(w http.ResponseWriter, r *http.Request, v visitor) {
	list, err := s.d.Studio.AppBatches(r.Context(), v.studio())
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "limits": map[string]int{"rows": studio.MaxBatchRows, "csv_kb": studio.MaxBatchCSV >> 10}})
}

// pageStartBatch takes the CSV as JSON {"file_name", "csv"} (the API takes JSON
// bodies only), puts it through the file scan, and starts the batch.
func (s *Server) pageStartBatch(w http.ResponseWriter, r *http.Request, v visitor) {
	var in struct {
		FileName string `json:"file_name"`
		CSV      string `json:"csv"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	specs, ok := s.batchSpecs(w, r, v)
	if !ok {
		return
	}
	name := path.Base(strings.ReplaceAll(strings.TrimSpace(in.FileName), `\`, "/"))
	if name == "." || name == "/" || name == "" {
		name = "batch.csv"
	}
	data := []byte(in.CSV)
	// An empty file is not worth scanning: the parser names the problem.
	if s.d.FileScan != nil && len(bytes.TrimSpace(data)) > 0 {
		err := s.d.FileScan.Check(r.Context(), filescan.Input{OrbitID: v.page.OrbitID, ActorID: "", Name: name, Source: "completion_batch",
			Size: int64(len(data)), R: bytes.NewReader(data), Profile: filescan.ProfileDocument, MaxSize: studio.MaxBatchCSV})
		if err != nil {
			if s.fileScanError(w, err) {
				return
			}
			s.d.Log.Error("batch csv scan failed", "err", err)
			writeError(w, http.StatusInternalServerError, "internal", "internal error")
			return
		}
	}
	columns, rows, err := studio.ParseBatchCSV(specs, data)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	b, err := s.d.Studio.StartBatch(r.Context(), v.studio(), name, columns, rows)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

func (s *Server) pageBatch(w http.ResponseWriter, r *http.Request, v visitor) {
	b, err := s.d.Studio.AppBatch(r.Context(), v.studio(), r.PathValue("batchID"), false)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *Server) pageBatchResults(w http.ResponseWriter, r *http.Request, v visitor) {
	b, err := s.d.Studio.AppBatch(r.Context(), v.studio(), r.PathValue("batchID"), true)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	name := strings.TrimSuffix(strings.ToLower(b.FileName), ".csv")
	name = strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' {
			return c
		}
		return '-'
	}, name)
	if name == "" {
		name = "batch"
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`-results.csv"`)
	if err := studio.WriteBatchCSV(w, &b.Batch, b.Rows); err != nil {
		s.d.Log.Warn("batch results export", "err", err)
	}
}

func (s *Server) pageStopBatch(w http.ResponseWriter, r *http.Request, v visitor) {
	if err := s.d.Studio.AppStopBatch(r.Context(), v.studio(), r.PathValue("batchID")); err != nil {
		s.studioError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- MCP ----

// completionTool is a text generator as an MCP tool: the form's fields are the
// tool's inputs, and the call returns the generated text.
func completionTool(app *studio.App) *mcpTool {
	props := map[string]any{}
	required := []string{}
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
		props[v.Name] = p
		if v.Required && v.Default == "" {
			required = append(required, v.Name)
		}
	}
	return &mcpTool{Name: "generate", Title: app.Name, Description: "Generate text with the text generator «" + app.Name + "»: fill in its fields and get one result.",
		InputSchema: map[string]any{"type": "object", "properties": props, "required": required}}
}

// mcpGenerate runs a text generator for an MCP call; the arguments are the form's values.
func (s *Server) mcpGenerate(r *http.Request, v studio.Visitor, args map[string]any) map[string]any {
	res, err := s.d.Studio.AppComplete(r.Context(), v, studio.ChatInput{Inputs: stringInputs(args)},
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
		"structuredContent": map[string]any{"answer": res.Answer, "message_id": res.MessageID},
	}
}
