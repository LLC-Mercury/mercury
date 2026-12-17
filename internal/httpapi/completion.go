package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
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
	api.HandleFunc("POST "+p+"/batches/{batchID}/resume", s.page(s.pageResumeBatch))

	// The console: batches of the draft, for editors and above.
	const c = o + "/assistants/{assistantID}/completion"
	api.HandleFunc("GET "+c+"/template.csv", s.authed(s.consoleBatchTemplate))
	api.HandleFunc("GET "+c+"/batches", s.authed(s.consoleBatches))
	api.HandleFunc("POST "+c+"/batches", s.authed(s.consoleStartBatch))
	api.HandleFunc("GET "+c+"/batches/{batchID}", s.authed(s.consoleBatch))
	api.HandleFunc("GET "+c+"/batches/{batchID}/results.csv", s.authed(s.consoleBatchResults))
	api.HandleFunc("POST "+c+"/batches/{batchID}/stop", s.authed(s.consoleStopBatch))
	api.HandleFunc("POST "+c+"/batches/{batchID}/resume", s.authed(s.consoleResumeBatch))

	// The Service API: batches of rows under an API key. ?user= names the end
	// user (default "anonymous"), who is the only one to read the batch.
	const sv = "/api/v1/service/completion"
	api.HandleFunc("GET "+sv+"/template.csv", s.serviceBatch(s.serviceBatchTemplate))
	api.HandleFunc("GET "+sv+"/batches", s.serviceBatch(s.serviceBatches))
	api.HandleFunc("POST "+sv+"/batches", s.serviceBatch(s.serviceStartBatch))
	api.HandleFunc("GET "+sv+"/batches/{batchID}", s.serviceBatch(s.serviceBatchOne))
	api.HandleFunc("GET "+sv+"/batches/{batchID}/results.csv", s.serviceBatch(s.serviceBatchResults))
	api.HandleFunc("POST "+sv+"/batches/{batchID}/stop", s.serviceBatch(s.serviceStopBatch))
	api.HandleFunc("POST "+sv+"/batches/{batchID}/resume", s.serviceBatch(s.serviceResumeBatch))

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

// ---- batches ----
//
// Three surfaces share one engine (studio/completion_batch.go) and the same
// limits (200 rows, 512 KB) and file scan:
//   - the public page: the visitor's own batches, on the published version;
//   - the console: a member's own batches, on the DRAFT (what the try-it pane
//     runs), editors and above, logged as source "console";
//   - the Service API: an end user's batches under an API key, on the
//     published version, with one batch at a time per key.

// isServiceBatchUpload reports the Service API call that starts a batch: its
// body may be a CSV or a multipart form as well as JSON.
func isServiceBatchUpload(r *http.Request) bool {
	return r.Method == http.MethodPost && r.URL.Path == "/api/v1/service/completion/batches"
}

// batchLimits is what a client may upload.
var batchLimits = map[string]int{"rows": studio.MaxBatchRows, "csv_kb": studio.MaxBatchCSV >> 10}

// batchSpecs reads the form of the page's text generator.
func (s *Server) batchSpecs(w http.ResponseWriter, r *http.Request, v studio.Visitor) ([]varspec.Spec, bool) {
	app, err := s.d.Studio.AppInfo(r.Context(), v)
	if err != nil {
		s.studioError(w, r, err)
		return nil, false
	}
	if app.Mode != "completion" {
		writeError(w, http.StatusNotFound, "not_found", "this app is not a text generator")
		return nil, false
	}
	return app.VariableSpecs, true
}

func writeTemplateCSV(w http.ResponseWriter, specs []varspec.Spec) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="template.csv"`)
	_, _ = w.Write([]byte(studio.BatchTemplateCSV(specs))) //nolint:gosec // a CSV download: text/csv served as an attachment
}

// upload is a batch CSV as a client sent it.
type upload struct {
	name string
	data []byte
	user string // Service API only: the end user the batch belongs to
}

// cleanBatchName keeps the base name of an uploaded file.
func cleanBatchName(n string) string {
	name := path.Base(strings.ReplaceAll(strings.TrimSpace(n), `\`, "/"))
	if name == "." || name == "/" || name == "" {
		return "batch.csv"
	}
	return name
}

// readUpload takes the CSV as the client sends it: JSON {"file_name", "csv"},
// a text/csv body (the name from ?file_name= or the Content-Disposition
// filename) or a multipart form with the file in "file". Every form is cut off
// a little above the CSV limit; the parser then names the problem.
func readUpload(w http.ResponseWriter, r *http.Request) (*upload, bool) {
	ctype, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	bad := func(msg string) (*upload, bool) {
		writeError(w, http.StatusBadRequest, "bad_request", msg)
		return nil, false
	}
	switch ctype {
	case "text/csv", "text/plain", "application/csv":
		data, err := io.ReadAll(io.LimitReader(r.Body, studio.MaxBatchCSV+1))
		if err != nil {
			return bad("could not read the body")
		}
		name := r.URL.Query().Get("file_name")
		if name == "" {
			if _, p, err := mime.ParseMediaType(r.Header.Get("Content-Disposition")); err == nil {
				name = p["filename"]
			}
		}
		return &upload{name: cleanBatchName(name), data: data, user: r.URL.Query().Get("user")}, true
	case "multipart/form-data":
		mr := multipart.NewReader(http.MaxBytesReader(w, r.Body, studio.MaxBatchCSV+(64<<10)), params["boundary"])
		u := &upload{user: r.URL.Query().Get("user")}
		var got bool
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				return bad("invalid multipart body")
			}
			switch {
			case part.FileName() != "" || part.FormName() == "file" || part.FormName() == "csv":
				if got {
					continue
				}
				data, err := io.ReadAll(io.LimitReader(part, studio.MaxBatchCSV+1))
				if err != nil {
					return bad("could not read the file")
				}
				u.data, got = data, true
				if u.name == "" {
					u.name = part.FileName()
				}
			case part.FormName() == "user" || part.FormName() == "file_name":
				v, _ := io.ReadAll(io.LimitReader(part, 512))
				if part.FormName() == "user" {
					u.user = string(v)
				} else {
					u.name = string(v)
				}
			}
		}
		if !got {
			return bad("send the CSV in the form field \"file\"")
		}
		u.name = cleanBatchName(u.name)
		return u, true
	case "", "application/json":
		var in struct {
			FileName string `json:"file_name"`
			CSV      string `json:"csv"`
			User     string `json:"user"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4*studio.MaxBatchCSV+4096)
		if err := decodeJSON(r, &in); err != nil {
			return bad("invalid JSON body")
		}
		user := in.User
		if user == "" {
			user = r.URL.Query().Get("user")
		}
		return &upload{name: cleanBatchName(in.FileName), data: []byte(in.CSV), user: user}, true
	}
	writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "send the CSV as text/csv, multipart/form-data or JSON {file_name, csv}")
	return nil, false
}

// startUpload puts the CSV through the file scan and the parser and starts the batch.
func (s *Server) startUpload(w http.ResponseWriter, r *http.Request, orbitID, actorID string, specs []varspec.Spec, u *upload,
	start func(name string, columns []string, rows []map[string]string) (*studio.BatchProgress, error)) {
	// An empty file is not worth scanning: the parser names the problem.
	if s.d.FileScan != nil && len(bytes.TrimSpace(u.data)) > 0 {
		err := s.d.FileScan.Check(r.Context(), filescan.Input{OrbitID: orbitID, ActorID: actorID, Name: u.name, Source: "completion_batch",
			Size: int64(len(u.data)), R: bytes.NewReader(u.data), Profile: filescan.ProfileDocument, MaxSize: studio.MaxBatchCSV})
		if err != nil {
			if s.fileScanError(w, err) {
				return
			}
			s.d.Log.Error("batch csv scan failed", "err", err)
			writeError(w, http.StatusInternalServerError, "internal", "internal error")
			return
		}
	}
	columns, rows, err := studio.ParseBatchCSV(specs, u.data)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	b, err := start(u.name, columns, rows)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

// writeResults sends a batch as CSV, with every answer in full.
func (s *Server) writeResults(w http.ResponseWriter, b *studio.BatchProgress) {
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

// ---- batches: the public page ----

func (s *Server) pageBatchTemplate(w http.ResponseWriter, r *http.Request, v visitor) {
	specs, ok := s.batchSpecs(w, r, v.studio())
	if !ok {
		return
	}
	writeTemplateCSV(w, specs)
}

func (s *Server) pageBatches(w http.ResponseWriter, r *http.Request, v visitor) {
	list, err := s.d.Studio.AppBatches(r.Context(), v.studio())
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "limits": batchLimits})
}

func (s *Server) pageStartBatch(w http.ResponseWriter, r *http.Request, v visitor) {
	u, ok := readUpload(w, r)
	if !ok {
		return
	}
	specs, ok := s.batchSpecs(w, r, v.studio())
	if !ok {
		return
	}
	s.startUpload(w, r, v.page.OrbitID, "", specs, u, func(name string, cols []string, rows []map[string]string) (*studio.BatchProgress, error) {
		return s.d.Studio.StartBatch(r.Context(), v.studio(), name, cols, rows)
	})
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
	s.writeResults(w, b)
}

func (s *Server) pageStopBatch(w http.ResponseWriter, r *http.Request, v visitor) {
	if err := s.d.Studio.AppStopBatch(r.Context(), v.studio(), r.PathValue("batchID")); err != nil {
		s.studioError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) pageResumeBatch(w http.ResponseWriter, r *http.Request, v visitor) {
	b, err := s.d.Studio.AppResumeBatch(r.Context(), v.studio(), r.PathValue("batchID"))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

// ---- batches: the console ----

func (s *Server) consoleBatchTemplate(w http.ResponseWriter, r *http.Request) {
	specs, err := s.d.Studio.ConsoleBatchForm(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeTemplateCSV(w, specs)
}

func (s *Server) consoleBatches(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Studio.ConsoleBatches(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "limits": batchLimits})
}

func (s *Server) consoleStartBatch(w http.ResponseWriter, r *http.Request) {
	orbitID, actor, id := r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID")
	u, ok := readUpload(w, r)
	if !ok {
		return
	}
	specs, err := s.d.Studio.ConsoleBatchForm(r.Context(), orbitID, actor, id)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	s.startUpload(w, r, orbitID, actor, specs, u, func(name string, cols []string, rows []map[string]string) (*studio.BatchProgress, error) {
		return s.d.Studio.ConsoleStartBatch(r.Context(), orbitID, actor, id, name, cols, rows)
	})
}

func (s *Server) consoleBatch(w http.ResponseWriter, r *http.Request) {
	b, err := s.d.Studio.ConsoleBatch(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), r.PathValue("batchID"), false)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *Server) consoleBatchResults(w http.ResponseWriter, r *http.Request) {
	b, err := s.d.Studio.ConsoleBatch(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), r.PathValue("batchID"), true)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	s.writeResults(w, b)
}

func (s *Server) consoleStopBatch(w http.ResponseWriter, r *http.Request) {
	if err := s.d.Studio.ConsoleStopBatch(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), r.PathValue("batchID")); err != nil {
		s.studioError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) consoleResumeBatch(w http.ResponseWriter, r *http.Request) {
	b, err := s.d.Studio.ConsoleResumeBatch(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), r.PathValue("batchID"))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

// ---- batches: the Service API ----

// serviceBatch names the end user of a batch call: ?user=, or "anonymous".
// A batch is read, stopped and resumed by the end user it was started for.
func (s *Server) serviceBatch(h func(http.ResponseWriter, *http.Request, studio.Visitor, string)) http.HandlerFunc {
	return s.service(func(w http.ResponseWriter, r *http.Request, v studio.Visitor) {
		user := r.URL.Query().Get("user")
		if user == "" {
			user = "anonymous"
		}
		if secret, ok := bearer(r); ok {
			v = studio.APIVisitor(secret, user)
		}
		h(w, r, v, user)
	})
}

func (s *Server) serviceBatchTemplate(w http.ResponseWriter, r *http.Request, v studio.Visitor, _ string) {
	specs, ok := s.batchSpecs(w, r, v)
	if !ok {
		return
	}
	writeTemplateCSV(w, specs)
}

func (s *Server) serviceBatches(w http.ResponseWriter, r *http.Request, v studio.Visitor, _ string) {
	list, err := s.d.Studio.AppBatches(r.Context(), v)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "limits": batchLimits})
}

func (s *Server) serviceStartBatch(w http.ResponseWriter, r *http.Request, v studio.Visitor, _ string) {
	u, ok := readUpload(w, r)
	if !ok {
		return
	}
	// The end user may also come with the upload (JSON or form field).
	if u.user != "" {
		if secret, ok := bearer(r); ok {
			v = studio.APIVisitor(secret, u.user)
		}
	}
	specs, ok := s.batchSpecs(w, r, v)
	if !ok {
		return
	}
	orbitID, err := s.d.Studio.VisitorOrbit(r.Context(), v)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	s.startUpload(w, r, orbitID, "", specs, u, func(name string, cols []string, rows []map[string]string) (*studio.BatchProgress, error) {
		return s.d.Studio.StartBatch(r.Context(), v, name, cols, rows)
	})
}

func (s *Server) serviceBatchOne(w http.ResponseWriter, r *http.Request, v studio.Visitor, _ string) {
	b, err := s.d.Studio.AppBatch(r.Context(), v, r.PathValue("batchID"), false)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *Server) serviceBatchResults(w http.ResponseWriter, r *http.Request, v studio.Visitor, _ string) {
	b, err := s.d.Studio.AppBatch(r.Context(), v, r.PathValue("batchID"), true)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	s.writeResults(w, b)
}

func (s *Server) serviceStopBatch(w http.ResponseWriter, r *http.Request, v studio.Visitor, _ string) {
	if err := s.d.Studio.AppStopBatch(r.Context(), v, r.PathValue("batchID")); err != nil {
		s.studioError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) serviceResumeBatch(w http.ResponseWriter, r *http.Request, v studio.Visitor, _ string) {
	b, err := s.d.Studio.AppResumeBatch(r.Context(), v, r.PathValue("batchID"))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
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
