package httpapi

import (
	"errors"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"mercury/internal/billing"
	"mercury/internal/library"
)

func (s *Server) registerLibrary(api routeMux) {
	if s.d.Library == nil {
		return
	}
	const lib = "/api/v1/orbits/{orbitID}/libraries/{libraryID}"
	const doc = lib + "/documents/{documentID}"
	api.HandleFunc("GET /api/v1/orbits/{orbitID}/libraries", s.authed(s.listLibraries))
	api.HandleFunc("POST /api/v1/orbits/{orbitID}/libraries", s.authed(s.createLibrary))
	api.HandleFunc("GET "+lib, s.authed(s.getLibrary))
	api.HandleFunc("PUT "+lib, s.authed(s.updateLibrary))
	api.HandleFunc("DELETE "+lib, s.authed(s.deleteLibrary))
	api.HandleFunc("POST "+lib+"/search", s.authed(s.searchLibrary))
	api.HandleFunc("GET "+lib+"/documents", s.authed(s.listDocuments))
	api.HandleFunc("POST "+lib+"/documents", s.authed(s.uploadDocument))
	api.HandleFunc("GET "+lib+"/metadata-keys", s.authed(s.metadataKeys))
	api.HandleFunc("GET "+doc, s.authed(s.getDocument))
	api.HandleFunc("PATCH "+doc, s.authed(s.updateDocument))
	api.HandleFunc("DELETE "+doc, s.authed(s.deleteDocument))
	api.HandleFunc("POST "+doc+"/actions/{action}", s.authed(s.documentAction))
	api.HandleFunc("POST "+doc+"/preview", s.authed(s.previewDocument))
	api.HandleFunc("GET "+doc+"/passages", s.authed(s.listPassages))
	api.HandleFunc("PATCH "+doc+"/passages/{passageID}", s.authed(s.updatePassage))
	s.registerLibraryStructure(api, lib, doc)
}

// isUpload reports whether a request is a document upload, which is the one
// place that takes multipart bodies larger than the usual limit.
func isUpload(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/orbits/") &&
		(strings.HasSuffix(r.URL.Path, "/documents") || strings.HasSuffix(r.URL.Path, "/qa-import") || strings.HasSuffix(r.URL.Path, "/pipeline/preview")) &&
		strings.Contains(r.URL.Path, "/libraries/")
}

func (s *Server) libraryError(w http.ResponseWriter, r *http.Request, err error) {
	if s.fileScanError(w, err) {
		return
	}
	if s.writePlanLimit(w, r, err) {
		return
	}
	var ee *library.ExternalError
	if errors.As(err, &ee) {
		writeError(w, externalStatus(ee.Code), ee.Code, ee.Message)
		return
	}
	var de *library.DocumentError
	if errors.As(err, &de) {
		status := http.StatusUnprocessableEntity
		if de.Code == "spend_limit" || de.Code == "spend_limit_reached" {
			writeError(w, http.StatusPaymentRequired, "spend_limit_reached", "the orbit has reached its monthly spend limit")
			return
		}
		writeError(w, status, de.Code, de.Detail)
		return
	}
	s.studioError(w, r, err)
}

func (s *Server) listLibraries(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Library.ListLibraries(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) createLibrary(w http.ResponseWriter, r *http.Request) {
	var in library.LibraryInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	l, err := s.d.Library.CreateLibrary(r.Context(), orbitID, accountID(r), in)
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "library.created", l)
	writeJSON(w, http.StatusCreated, l)
}

func (s *Server) getLibrary(w http.ResponseWriter, r *http.Request) {
	l, err := s.d.Library.GetLibrary(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), accountID(r))
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (s *Server) updateLibrary(w http.ResponseWriter, r *http.Request) {
	var in library.LibraryInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	l, err := s.d.Library.UpdateLibrary(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), accountID(r), in)
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (s *Server) deleteLibrary(w http.ResponseWriter, r *http.Request) {
	orbitID, id := r.PathValue("orbitID"), r.PathValue("libraryID")
	if err := s.d.Library.DeleteLibrary(r.Context(), orbitID, id, accountID(r)); err != nil {
		s.libraryError(w, r, err)
		return
	}
	s.audit(r, orbitID, "library.delete", id, nil)
	s.publishOrbit(orbitID, "library.deleted", map[string]string{"id": id})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) searchLibrary(w http.ResponseWriter, r *http.Request) {
	// top_k and min_score are read as pointers: leaving them out means "the
	// library's setting", but sending 0 for top_k is a mistake to report.
	var in struct {
		library.Query
		TopK     *int     `json:"top_k"`
		MinScore *float64 `json:"min_score"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	q := in.Query
	if in.TopK != nil {
		if *in.TopK < 1 {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]apiError{"error": {Code: "validation", Message: "top_k is at least 1", Field: "top_k", Reason: "invalid"}})
			return
		}
		q.TopK = *in.TopK
	}
	if in.MinScore != nil {
		if *in.MinScore < 0 || *in.MinScore > 1 {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]apiError{"error": {Code: "validation", Message: "min_score is between 0 and 1", Field: "min_score", Reason: "invalid"}})
			return
		}
		q.MinScore = *in.MinScore
	}
	res, err := s.d.Library.Search(r.Context(), r.PathValue("orbitID"), accountID(r), []string{r.PathValue("libraryID")}, q)
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) listDocuments(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Library.ListDocuments(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), accountID(r))
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

// uploadDocument streams the first file of a multipart form to storage
// without buffering it in memory or in a temporary form file.
func (s *Server) uploadDocument(w http.ResponseWriter, r *http.Request) {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt != "multipart/form-data" {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "send the file as multipart/form-data")
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid multipart body")
		return
	}
	for {
		part, err := mr.NextPart()
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "no file in the request")
			return
		}
		if part.FormName() != "file" || part.FileName() == "" {
			_ = part.Close()
			continue
		}
		if !s.planGate(w, r, r.PathValue("orbitID"), billing.LimitDocuments, 1) || !s.planGate(w, r, r.PathValue("orbitID"), billing.LimitStorage, max(r.ContentLength, 0)) {
			_ = part.Close()
			return
		}
		d, err := s.d.Library.Upload(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), accountID(r), part.FileName(), part)
		_ = part.Close()
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "file is too large")
			return
		}
		if err != nil {
			s.libraryError(w, r, err)
			return
		}
		writeJSON(w, http.StatusCreated, d)
		return
	}
}

func (s *Server) getDocument(w http.ResponseWriter, r *http.Request) {
	d, err := s.d.Library.GetDocument(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), r.PathValue("documentID"), accountID(r))
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// updateDocument sets a document's metadata: {"metadata": {...}}.
func (s *Server) updateDocument(w http.ResponseWriter, r *http.Request) {
	var in library.DocumentInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	d, err := s.d.Library.UpdateDocument(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), r.PathValue("documentID"), accountID(r), in)
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// metadataKeys lists the keys a library's documents use, for filter pickers.
func (s *Server) metadataKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.d.Library.MetadataKeys(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), accountID(r))
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": keys})
}

func (s *Server) deleteDocument(w http.ResponseWriter, r *http.Request) {
	if err := s.d.Library.DeleteDocument(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), r.PathValue("documentID"), accountID(r)); err != nil {
		s.libraryError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) documentAction(w http.ResponseWriter, r *http.Request) {
	d, err := s.d.Library.DocumentAction(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), r.PathValue("documentID"),
		accountID(r), r.PathValue("action"))
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) previewDocument(w http.ResponseWriter, r *http.Request) {
	var set library.ChunkSettings
	if err := decodeJSON(r, &set); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	chunks, total, err := s.d.Library.Preview(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), r.PathValue("documentID"), accountID(r), set)
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": chunks, "total": total})
}

func (s *Server) listPassages(w http.ResponseWriter, r *http.Request) {
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit == 0 {
		limit = 30
	}
	list, total, err := s.d.Library.ListPassages(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), r.PathValue("documentID"),
		accountID(r), offset, limit)
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "total": total})
}

func (s *Server) updatePassage(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("passageID"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "passage not found")
		return
	}
	var in library.PassageInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	p, err := s.d.Library.UpdatePassage(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), r.PathValue("documentID"), accountID(r), id, in)
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}
