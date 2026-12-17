package httpapi

import (
	"errors"
	"mime"
	"net/http"
	"strconv"

	"mercury/internal/billing"
)

// registerLibraryStructure adds the routes of parent-child and Q&A libraries:
// parents of a document, and importing question-answer pairs from a CSV.
func (s *Server) registerLibraryStructure(api routeMux, lib, doc string) {
	api.HandleFunc("GET "+doc+"/parents", s.authed(s.listParents))
	api.HandleFunc("PATCH "+doc+"/parents/{parentID}", s.authed(s.updateParent))
	api.HandleFunc("POST "+lib+"/qa-import", s.authed(s.importQA))
}

func (s *Server) listParents(w http.ResponseWriter, r *http.Request) {
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit == 0 {
		limit = 20
	}
	list, total, err := s.d.Library.ListParents(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), r.PathValue("documentID"),
		accountID(r), offset, limit)
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "total": total})
}

func (s *Server) updateParent(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("parentID"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "passage not found")
		return
	}
	var in struct {
		Content string `json:"content"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	p, err := s.d.Library.UpdateParent(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), r.PathValue("documentID"), accountID(r), id, in.Content)
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// importQA takes the first file of a multipart form as a CSV of
// question-answer pairs.
func (s *Server) importQA(w http.ResponseWriter, r *http.Request) {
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
		d, err := s.d.Library.ImportQA(r.Context(), r.PathValue("orbitID"), r.PathValue("libraryID"), accountID(r), part.FileName(), part)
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
