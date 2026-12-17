package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"mercury/internal/library"
)

// registerLibraryKnowledge adds the knowledge section's routes: pipelines of
// a library, the orbit's external knowledge APIs, and the data source
// connections page.
func (s *Server) registerLibraryKnowledge(api routeMux) {
	if s.d.Library == nil {
		return
	}
	const lib = "/api/v1/orbits/{orbitID}/libraries/{libraryID}/pipeline"
	api.HandleFunc("GET "+lib, s.authed(s.getPipeline))
	api.HandleFunc("PUT "+lib, s.authed(s.savePipeline))
	api.HandleFunc("POST "+lib+"/reprocess", s.authed(s.reprocessPipeline))
	api.HandleFunc("POST "+lib+"/preview", s.authed(s.previewPipeline))

	const ext = "/api/v1/orbits/{orbitID}/external-knowledge-apis"
	api.HandleFunc("GET "+ext, s.authed(s.listExternalAPIs))
	api.HandleFunc("POST "+ext, s.authed(s.createExternalAPI))
	// check is a literal path: it wins over {apiID} for POST.
	api.HandleFunc("POST "+ext+"/check", s.authed(s.checkExternalAPI))
	api.HandleFunc("PATCH "+ext+"/{apiID}", s.authed(s.updateExternalAPI))
	api.HandleFunc("DELETE "+ext+"/{apiID}", s.authed(s.deleteExternalAPI))

	const ds = "/api/v1/orbits/{orbitID}/data-sources"
	api.HandleFunc("GET "+ds, s.authed(s.listDataSources))
	api.HandleFunc("POST "+ds, s.authed(s.connectDataSource))
	api.HandleFunc("POST "+ds+"/{connectionID}/reconnect", s.authed(s.reconnectDataSource))
	api.HandleFunc("DELETE "+ds+"/{connectionID}", s.authed(s.disconnectDataSource))
}

// externalStatus is the HTTP status for an external knowledge API that did not answer.
func externalStatus(code string) int {
	switch code {
	case "external_timeout":
		return http.StatusGatewayTimeout
	case "egress_blocked":
		return http.StatusUnprocessableEntity
	case "external_off":
		return http.StatusServiceUnavailable
	}
	return http.StatusBadGateway
}

// --- pipelines ---

func (s *Server) getPipeline(w http.ResponseWriter, r *http.Request) {
	p, err := s.d.Library.GetPipeline(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), accountID(r))
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) savePipeline(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Steps []library.PipelineStep `json:"steps"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID, id := r.PathValue("orbitID"), r.PathValue("libraryID")
	p, err := s.d.Library.SavePipeline(r.Context(), orbitID, id, accountID(r), in.Steps)
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "library.pipeline", map[string]any{"library_id": id, "version": p.Version})
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) reprocessPipeline(w http.ResponseWriter, r *http.Request) {
	n, err := s.d.Library.ReprocessPipeline(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), accountID(r))
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]int{"queued": n})
}

// previewPipeline runs a pipeline on a sample without storing anything. The
// sample is an uploaded file (multipart: "file", and "steps" with the
// pipeline as JSON) or a document ({"document_id", "steps"}). Without steps
// the saved pipeline runs.
func (s *Server) previewPipeline(w http.ResponseWriter, r *http.Request) {
	orbitID, id := r.PathValue("orbitID"), r.PathValue("libraryID")
	var in library.PreviewInput
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt == "multipart/form-data" {
		mr, err := r.MultipartReader()
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid multipart body")
			return
		}
		var sample []byte
		maxSample := s.d.MaxUpload
		if maxSample <= 0 {
			maxSample = 15 << 20
		}
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", "invalid multipart body")
				return
			}
			switch {
			case part.FormName() == "steps":
				raw, err := io.ReadAll(io.LimitReader(part, 65<<10))
				if err == nil && len(raw) > 0 {
					err = json.Unmarshal(raw, &in.Steps)
				}
				if err != nil {
					_ = part.Close()
					writeError(w, http.StatusBadRequest, "bad_request", "steps must be a JSON array")
					return
				}
			case part.FormName() == "file" && part.FileName() != "":
				in.Name = part.FileName()
				sample, err = io.ReadAll(io.LimitReader(part, maxSample+1))
				if err != nil {
					var mbe *http.MaxBytesError
					_ = part.Close()
					if errors.As(err, &mbe) {
						writeError(w, http.StatusRequestEntityTooLarge, "too_large", "file is too large")
						return
					}
					writeError(w, http.StatusBadRequest, "bad_request", "could not read the file")
					return
				}
			}
			_ = part.Close()
		}
		if sample != nil {
			in.Data = bytes.NewReader(sample)
		}
	} else {
		var body struct {
			DocumentID string                 `json:"document_id"`
			Steps      []library.PipelineStep `json:"steps"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
			return
		}
		in.DocumentID, in.Steps = body.DocumentID, body.Steps
	}
	pv, err := s.d.Library.PreviewPipeline(r.Context(), orbitID, id, accountID(r), in)
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, pv)
}

// --- external knowledge APIs ---

func (s *Server) listExternalAPIs(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Library.ListExternalAPIs(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) createExternalAPI(w http.ResponseWriter, r *http.Request) {
	var in library.ExternalAPIInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	a, err := s.d.Library.CreateExternalAPI(r.Context(), orbitID, accountID(r), in)
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	s.audit(r, orbitID, "external_knowledge_api.create", a.ID, map[string]any{"name": a.Name, "endpoint": a.Endpoint})
	writeJSON(w, http.StatusCreated, a)
}

func (s *Server) updateExternalAPI(w http.ResponseWriter, r *http.Request) {
	var in library.ExternalAPIInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID, id := r.PathValue("orbitID"), r.PathValue("apiID")
	a, err := s.d.Library.UpdateExternalAPI(r.Context(), orbitID, id, accountID(r), in)
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	s.audit(r, orbitID, "external_knowledge_api.update", id, map[string]any{"name": a.Name, "key_changed": in.APIKey != nil})
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) deleteExternalAPI(w http.ResponseWriter, r *http.Request) {
	orbitID, id := r.PathValue("orbitID"), r.PathValue("apiID")
	if err := s.d.Library.DeleteExternalAPI(r.Context(), orbitID, id, accountID(r)); err != nil {
		s.libraryError(w, r, err)
		return
	}
	s.audit(r, orbitID, "external_knowledge_api.delete", id, nil)
	w.WriteHeader(http.StatusNoContent)
}

// checkExternalAPI sends a test query. A failure of the API is a normal
// answer ({"ok": false, "code": ...}) so the console can say why.
func (s *Server) checkExternalAPI(w http.ResponseWriter, r *http.Request) {
	var in library.ExternalCheckInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	res, err := s.d.Library.CheckExternalAPI(r.Context(), r.PathValue("orbitID"), accountID(r), in)
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// --- data sources ---

func (s *Server) dataSourceError(w http.ResponseWriter, r *http.Request, err error) {
	var in *library.InUseError
	if errors.As(err, &in) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]any{"code": "in_use",
			"message": "documents of this connection are used by knowledge bases; disconnecting deletes them",
			"extra":   map[string]any{"libraries": in.Libraries, "documents": in.Documents}}})
		return
	}
	s.sourceError(w, r, err)
}

func (s *Server) listDataSources(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Library.ListConnections(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.dataSourceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

// connectDataSource connects a new source to a library from the data sources page.
func (s *Server) connectDataSource(w http.ResponseWriter, r *http.Request) {
	var in struct {
		LibraryID string `json:"library_id"`
		library.SourceInput
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	src, err := s.d.Library.ConnectSource(r.Context(), orbitID, accountID(r), in.LibraryID, in.SourceInput)
	if err != nil {
		s.dataSourceError(w, r, err)
		return
	}
	s.audit(r, orbitID, "data_source.connect", src.ID, map[string]any{"kind": src.Kind, "library_id": in.LibraryID})
	writeJSON(w, http.StatusCreated, src)
}

func (s *Server) reconnectDataSource(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID, id := r.PathValue("orbitID"), r.PathValue("connectionID")
	c, err := s.d.Library.ReconnectConnection(r.Context(), orbitID, id, accountID(r), in.Token)
	if err != nil {
		s.dataSourceError(w, r, err)
		return
	}
	s.audit(r, orbitID, "data_source.reconnect", id, map[string]any{"kind": c.Kind, "sources": len(c.Libraries)})
	writeJSON(w, http.StatusOK, c)
}

// disconnectDataSource removes a connection. One whose documents are in use
// answers 409 in_use with the knowledge bases; ?force=true deletes anyway.
func (s *Server) disconnectDataSource(w http.ResponseWriter, r *http.Request) {
	orbitID, id := r.PathValue("orbitID"), r.PathValue("connectionID")
	force := r.URL.Query().Get("force") == "true"
	removed, c, err := s.d.Library.DisconnectConnection(r.Context(), orbitID, id, accountID(r), force)
	if err != nil {
		s.dataSourceError(w, r, err)
		return
	}
	s.audit(r, orbitID, "data_source.disconnect", id, map[string]any{"kind": c.Kind, "sources": len(c.Libraries), "removed_documents": removed, "forced": force})
	writeJSON(w, http.StatusOK, map[string]int{"removed_documents": removed})
}
