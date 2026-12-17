package httpapi

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"mercury/internal/billing"
	"mercury/internal/library"
	"mercury/internal/library/meta"
)

// The knowledge Service API: orbit-level keys (mkb-...) for searching knowledge
// bases and managing the documents of internal ones from outside the console.
// The admin routes manage the keys; the service routes below them are called
// with a key and nothing else.
//
// IP policies: the API is an access point of its own, "knowledge", whose
// "app" is the key (see netpolicy.PointKnowledge). The console assigns policies
// to a key with the usual /apps/{keyID}/ip-policies routes, so each key can be
// limited to the addresses its system calls from. ipGuard checks it before the
// key is looked up, as for the other Service API keys.

const (
	knowledgeBase     = "/api/v1/service/knowledge"
	maxKnowledgeTopK  = 50
	knowledgePageSize = 20
)

func (s *Server) registerKnowledgeAPI(api routeMux) {
	if s.d.Library == nil {
		return
	}
	const o = "/api/v1/orbits/{orbitID}/knowledge-keys"
	api.HandleFunc("GET "+o, s.authed(s.listKnowledgeKeys))
	api.HandleFunc("POST "+o, s.authed(s.createKnowledgeKey))
	api.HandleFunc("PATCH "+o+"/{keyID}", s.authed(s.updateKnowledgeKey))
	api.HandleFunc("DELETE "+o+"/{keyID}", s.authed(s.deleteKnowledgeKey))

	const b = knowledgeBase + "/bases"
	const d = b + "/{id}/documents"
	api.HandleFunc("GET "+b, s.knowledge(s.kbList))
	api.HandleFunc("POST "+b+"/{id}/search", s.knowledge(s.kbSearch))
	api.HandleFunc("GET "+d, s.knowledge(s.kbListDocuments))
	api.HandleFunc("POST "+d, s.knowledge(s.kbCreateDocument))
	api.HandleFunc("GET "+d+"/{docID}", s.knowledge(s.kbGetDocument))
	api.HandleFunc("PUT "+d+"/{docID}", s.knowledge(s.kbReplaceDocument))
	api.HandleFunc("DELETE "+d+"/{docID}", s.knowledge(s.kbDeleteDocument))
	api.HandleFunc("GET "+d+"/{docID}/chunks", s.knowledge(s.kbChunks))
}

// isKnowledgeUpload reports whether a request may carry a document file: the
// create and replace calls of the knowledge API.
func isKnowledgeUpload(r *http.Request) bool {
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		return false
	}
	rest, ok := strings.CutPrefix(r.URL.Path, knowledgeBase+"/bases/")
	if !ok {
		return false
	}
	parts := strings.Split(rest, "/")
	return (r.Method == http.MethodPost && len(parts) == 2 && parts[1] == "documents") ||
		(r.Method == http.MethodPut && len(parts) == 3 && parts[1] == "documents")
}

// --- keys (console, admins) ---------------------------------------------

func (s *Server) knowledgeKeyError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, library.ErrTooManyKeys) {
		writeError(w, http.StatusConflict, "too_many_keys", err.Error())
		return
	}
	s.libraryError(w, r, err)
}

func (s *Server) listKnowledgeKeys(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Library.ListKeys(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.knowledgeKeyError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "max": library.MaxKeys})
}

func keyAuditMeta(k *library.Key) map[string]any {
	m := map[string]any{"name": k.Name, "access": k.Access, "all_bases": k.AllBases}
	if !k.AllBases {
		m["library_ids"] = k.LibraryIDs
	}
	if k.ExpiresAt != nil {
		m["expires_at"] = k.ExpiresAt
	}
	return m
}

func (s *Server) createKnowledgeKey(w http.ResponseWriter, r *http.Request) {
	var in library.KeyInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	k, secret, err := s.d.Library.CreateKey(r.Context(), orbitID, accountID(r), in)
	if err != nil {
		s.knowledgeKeyError(w, r, err)
		return
	}
	s.audit(r, orbitID, "knowledge_key.create", k.ID, keyAuditMeta(k))
	writeJSON(w, http.StatusCreated, map[string]any{"key": k, "secret": secret})
}

func (s *Server) updateKnowledgeKey(w http.ResponseWriter, r *http.Request) {
	var in library.KeyInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	k, err := s.d.Library.UpdateKey(r.Context(), orbitID, accountID(r), r.PathValue("keyID"), in)
	if err != nil {
		s.knowledgeKeyError(w, r, err)
		return
	}
	s.audit(r, orbitID, "knowledge_key.update", k.ID, keyAuditMeta(k))
	writeJSON(w, http.StatusOK, k)
}

func (s *Server) deleteKnowledgeKey(w http.ResponseWriter, r *http.Request) {
	orbitID, id := r.PathValue("orbitID"), r.PathValue("keyID")
	name := ""
	if k, err := s.d.Library.GetKey(r.Context(), orbitID, accountID(r), id); err == nil {
		name = k.Name
	}
	if err := s.d.Library.DeleteKey(r.Context(), orbitID, accountID(r), id); err != nil {
		s.knowledgeKeyError(w, r, err)
		return
	}
	s.audit(r, orbitID, "knowledge_key.revoke", id, map[string]any{"name": name})
	w.WriteHeader(http.StatusNoContent)
}

// --- the service API ------------------------------------------------------

type knowledgeHandler func(w http.ResponseWriter, r *http.Request, k *library.KeyAccess)

// knowledge authenticates a call with a knowledge key, counts it against the
// key's rate limit and passes on what the key may reach.
func (s *Server) knowledge(h knowledgeHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		secret, ok := bearer(r)
		if !ok || !strings.HasPrefix(secret, library.KeyPrefix) {
			writeError(w, http.StatusUnauthorized, "invalid_api_key", "send a knowledge API key as Authorization: Bearer mkb-...")
			return
		}
		if !s.keyAllowed(s.keyLimit, r, "key:", secret) {
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many requests for this key, try again in a minute")
			return
		}
		k, err := s.d.Library.VerifyKey(r.Context(), secret)
		switch {
		case errors.Is(err, library.ErrBadKey):
			writeError(w, http.StatusUnauthorized, "invalid_api_key", "the API key is invalid or revoked")
			return
		case errors.Is(err, library.ErrKeyExpired):
			writeError(w, http.StatusUnauthorized, "api_key_expired", "the API key has expired")
			return
		case err != nil:
			s.d.Log.Error("knowledge key check failed", "err", err)
			writeError(w, http.StatusInternalServerError, "internal", "internal error")
			return
		}
		h(w, r, k)
	}
}

// base finds a base the key may reach. Bases outside its scope look missing.
// documents: the call is about documents, which need a read-write key and an
// internal base.
func (s *Server) kbBase(w http.ResponseWriter, r *http.Request, k *library.KeyAccess, documents bool) (*library.Library, bool) {
	id := r.PathValue("id")
	if !k.Allows(id) {
		writeError(w, http.StatusNotFound, "not_found", "no such knowledge base")
		return nil, false
	}
	l, err := s.d.Library.GetLibrary(r.Context(), k.OrbitID, id, k.Actor())
	if err != nil {
		s.libraryError(w, r, err)
		return nil, false
	}
	if documents {
		if !k.Write {
			writeError(w, http.StatusForbidden, "key_read_only", "this key is read-only: use a read-write key to manage documents")
			return nil, false
		}
		if l.IsExternal() {
			writeError(w, http.StatusConflict, "external_base", "this knowledge base is external: it has no documents of its own")
			return nil, false
		}
	}
	return l, true
}

type kbInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Kind        string `json:"kind"`
	Documents   int    `json:"documents"`
}

func (s *Server) kbList(w http.ResponseWriter, r *http.Request, k *library.KeyAccess) {
	libs, err := s.d.Library.KeyBases(r.Context(), k)
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	out := make([]kbInfo, 0, len(libs))
	for _, l := range libs {
		out = append(out, kbInfo{ID: l.ID, Name: l.Name, Description: l.Description, Kind: l.Kind, Documents: l.Documents})
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out, "access": accessName(k)})
}

func accessName(k *library.KeyAccess) string {
	if k.Write {
		return library.AccessWrite
	}
	return library.AccessRead
}

type kbSearchRequest struct {
	Query          string       `json:"query"`
	TopK           int          `json:"top_k"`
	ScoreThreshold float64      `json:"score_threshold"`
	Rerank         *bool        `json:"rerank"`
	MetadataFilter *meta.Filter `json:"metadata_filter"`
}

type kbCitation struct {
	BaseID       string `json:"base_id"`
	DocumentID   string `json:"document_id,omitempty"`
	DocumentName string `json:"document_name"`
	Page         int    `json:"page,omitempty"`
	Position     int    `json:"position,omitempty"`
	External     bool   `json:"external,omitempty"`
}

type kbHit struct {
	Content  string         `json:"content"`
	Score    float64        `json:"score"`
	Document kbDocRef       `json:"document"`
	BaseID   string         `json:"base_id"`
	Metadata map[string]any `json:"metadata"`
	Citation kbCitation     `json:"citation"`
	Page     int            `json:"page,omitempty"`
	Position int            `json:"position,omitempty"`
	External bool           `json:"external,omitempty"`
	Rerank   *float64       `json:"rerank_score,omitempty"`
}

type kbDocRef struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
}

func (s *Server) kbSearch(w http.ResponseWriter, r *http.Request, k *library.KeyAccess) {
	var in kbSearchRequest
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	switch {
	case strings.TrimSpace(in.Query) == "":
		writeError(w, http.StatusUnprocessableEntity, "validation_failed", "query is required")
		return
	case in.TopK < 0 || in.TopK > maxKnowledgeTopK:
		writeError(w, http.StatusUnprocessableEntity, "validation_failed", "top_k is between 1 and "+strconv.Itoa(maxKnowledgeTopK))
		return
	case in.ScoreThreshold < 0 || in.ScoreThreshold > 1:
		writeError(w, http.StatusUnprocessableEntity, "validation_failed", "score_threshold is between 0 and 1")
		return
	}
	l, ok := s.kbBase(w, r, k, false)
	if !ok {
		return
	}
	// The same search as retrieval testing in the console.
	res, err := s.d.Library.Search(r.Context(), k.OrbitID, k.Actor(), []string{l.ID}, library.Query{
		Text: in.Query, TopK: in.TopK, MinScore: in.ScoreThreshold, Rerank: in.Rerank, Filter: in.MetadataFilter})
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	hits := make([]kbHit, 0, len(res.Hits))
	citations := []kbCitation{}
	seen := map[string]bool{}
	for _, h := range res.Hits {
		c := kbCitation{BaseID: l.ID, DocumentID: h.DocumentID, DocumentName: h.DocumentName, Page: h.Page, Position: h.Position, External: h.External}
		hits = append(hits, kbHit{Content: h.Content, Score: h.Score, Document: kbDocRef{ID: h.DocumentID, Name: h.DocumentName},
			BaseID: l.ID, Metadata: h.Metadata, Citation: c, Page: h.Page, Position: h.Position, External: h.External, Rerank: h.Rerank})
		if key := h.DocumentID + "\x00" + h.DocumentName; !seen[key] {
			seen[key] = true
			citations = append(citations, kbCitation{BaseID: l.ID, DocumentID: h.DocumentID, DocumentName: h.DocumentName, External: h.External})
		}
	}
	out := map[string]any{"hits": hits, "citations": citations, "took_ms": res.TookMs}
	if res.Partial {
		out["partial"] = true
	}
	if res.RerankError != "" {
		out["rerank_error"] = res.RerankError
	}
	writeJSON(w, http.StatusOK, out)
}

func pageParams(r *http.Request) (offset, limit int) {
	offset, _ = strconv.Atoi(r.URL.Query().Get("offset"))
	limit, _ = strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = knowledgePageSize
	}
	return max(offset, 0), min(limit, 100)
}

func (s *Server) kbListDocuments(w http.ResponseWriter, r *http.Request, k *library.KeyAccess) {
	l, ok := s.kbBase(w, r, k, true)
	if !ok {
		return
	}
	all, err := s.d.Library.ListDocuments(r.Context(), k.OrbitID, l.ID, k.Actor())
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	offset, limit := pageParams(r)
	total := len(all)
	offset = min(offset, total)
	writeJSON(w, http.StatusOK, map[string]any{"data": all[offset:min(offset+limit, total)], "total": total, "offset": offset, "limit": limit})
}

func (s *Server) kbGetDocument(w http.ResponseWriter, r *http.Request, k *library.KeyAccess) {
	l, ok := s.kbBase(w, r, k, true)
	if !ok {
		return
	}
	d, err := s.d.Library.GetDocument(r.Context(), k.OrbitID, l.ID, r.PathValue("docID"), k.Actor())
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// kbFile is the file of a create or replace call: an uploaded part (multipart)
// or the text of a JSON body. close releases the part.
func (s *Server) kbFile(w http.ResponseWriter, r *http.Request) (name string, body io.Reader, done func(), ok bool) {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch mt {
	case "multipart/form-data":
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
			if part.FormName() == "file" && part.FileName() != "" {
				return part.FileName(), part, func() { _ = part.Close() }, true
			}
			_ = part.Close()
		}
	case "application/json":
		var in struct {
			Name string `json:"name"`
			Text string `json:"text"`
		}
		if err := decodeJSON(r, &in); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
			return
		}
		if strings.TrimSpace(in.Text) == "" {
			writeError(w, http.StatusUnprocessableEntity, "validation_failed", "text is required")
			return
		}
		name = strings.TrimSpace(in.Name)
		if name != "" && filepath.Ext(name) == "" {
			name += ".txt"
		}
		return name, strings.NewReader(in.Text), func() {}, true
	}
	writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "send multipart/form-data with a file, or JSON {name, text}")
	return
}

func (s *Server) kbUploadError(w http.ResponseWriter, r *http.Request, err error) {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "file is too large")
		return
	}
	s.libraryError(w, r, err)
}

func (s *Server) kbCreateDocument(w http.ResponseWriter, r *http.Request, k *library.KeyAccess) {
	l, ok := s.kbBase(w, r, k, true)
	if !ok {
		return
	}
	// Refuse early what the plan cannot take, before the file is read; the
	// library service checks again with the real size.
	if s.d.Billing != nil {
		if !s.planCheck(w, r, s.d.Billing.Check(r.Context(), k.OrbitID, billing.LimitDocuments, 1)) ||
			!s.planCheck(w, r, s.d.Billing.Check(r.Context(), k.OrbitID, billing.LimitStorage, max(r.ContentLength, 0))) {
			return
		}
	}
	name, body, done, ok := s.kbFile(w, r)
	if !ok {
		return
	}
	defer done()
	// The plan's document and storage limits, the file scan and the size limit
	// are applied by the library service itself.
	d, err := s.d.Library.Upload(r.Context(), k.OrbitID, l.ID, k.Actor(), name, body)
	if err != nil {
		s.kbUploadError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

func (s *Server) kbReplaceDocument(w http.ResponseWriter, r *http.Request, k *library.KeyAccess) {
	l, ok := s.kbBase(w, r, k, true)
	if !ok {
		return
	}
	name, body, done, ok := s.kbFile(w, r)
	if !ok {
		return
	}
	defer done()
	d, err := s.d.Library.ReplaceDocument(r.Context(), k.OrbitID, l.ID, r.PathValue("docID"), k.Actor(), name, body)
	if err != nil {
		s.kbUploadError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) kbDeleteDocument(w http.ResponseWriter, r *http.Request, k *library.KeyAccess) {
	l, ok := s.kbBase(w, r, k, true)
	if !ok {
		return
	}
	if err := s.d.Library.DeleteDocument(r.Context(), k.OrbitID, l.ID, r.PathValue("docID"), k.Actor()); err != nil {
		s.libraryError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) kbChunks(w http.ResponseWriter, r *http.Request, k *library.KeyAccess) {
	l, ok := s.kbBase(w, r, k, true)
	if !ok {
		return
	}
	offset, limit := pageParams(r)
	list, total, err := s.d.Library.ListPassages(r.Context(), k.OrbitID, l.ID, r.PathValue("docID"), k.Actor(), offset, limit)
	if err != nil {
		s.libraryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "total": total, "offset": offset, "limit": limit})
}
