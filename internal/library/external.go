package library

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"mercury/internal/egress"
	"mercury/internal/identity"
	"mercury/internal/library/meta"
	"mercury/internal/secrets"
)

// Library kinds.
const (
	KindInternal = "internal"
	KindExternal = "external"
)

// Defaults and limits of external knowledge.
const (
	// externalTimeout bounds one call to an external knowledge API.
	externalTimeout = 15 * time.Second
	// maxExternalReply bounds what is read from an external API's reply.
	maxExternalReply = 4 << 20
	maxExternalRecs  = 50
	maxExternalAPIs  = 20
)

// ExternalAPI is an external knowledge API of an orbit: an endpoint that
// answers the protocol in docs/external-knowledge.md. The key is never returned.
type ExternalAPI struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Endpoint  string    `json:"endpoint"`
	HasKey    bool      `json:"has_key"`
	Libraries int       `json:"libraries"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	orbitID string
	sealed  []byte
}

// ExternalAPIInput creates or changes an API. On update, nil fields stay.
type ExternalAPIInput struct {
	Name     *string `json:"name"`
	Endpoint *string `json:"endpoint"`
	APIKey   *string `json:"api_key"`
}

// ExternalBinding binds an external library to an API and a remote knowledge base.
type ExternalBinding struct {
	APIID       string  `json:"api_id"`
	KnowledgeID string  `json:"knowledge_id"`
	TopK        int     `json:"top_k"`
	Threshold   float64 `json:"score_threshold"`
}

// ExternalError is why an external knowledge API could not answer. Code is
// stable: egress_blocked, external_timeout, external_unreachable,
// external_unauthorized, external_error, external_bad_response, external_off.
type ExternalError struct {
	Code    string
	Message string
	// Status is the HTTP status the API answered with, if it did.
	Status int
}

func (e *ExternalError) Error() string { return e.Code + ": " + e.Message }

// LibraryError is a library that could not be searched in a result that has hits from others.
type LibraryError struct {
	LibraryID string `json:"library_id"`
	Code      string `json:"code"`
	Message   string `json:"message"`
}

var errExternalOff = &ExternalError{Code: "external_off", Message: "external knowledge is not enabled on this server"}

// externalOptions are what calls to external knowledge APIs need.
type externalOptions struct {
	Keys    *secrets.Keyring
	Client  *http.Client
	Timeout time.Duration
}

func parseExternal(raw string) *ExternalBinding {
	if raw == "" {
		return nil
	}
	var b ExternalBinding
	if json.Unmarshal([]byte(raw), &b) != nil || b.APIID == "" {
		return nil
	}
	return &b
}

func requireInternal(l *Library) error {
	if l.IsExternal() {
		return validation("library", "external", "this knowledge base is external: it has no documents of its own")
	}
	return nil
}

func externalAD(id string) []byte { return []byte("external_knowledge_apis:" + id) }

// --- storage ---

const externalSelect = `SELECT id, orbit_id, name, endpoint, key_sealed, created_at, updated_at,
	(SELECT COUNT(*) FROM libraries l WHERE l.orbit_id = e.orbit_id AND l.kind = 'external' AND l.external_json LIKE '%"' || e.id || '"%')
	FROM external_knowledge_apis e`

func scanExternalAPI(row interface{ Scan(...any) error }) (*ExternalAPI, error) {
	var a ExternalAPI
	var created, updated int64
	if err := row.Scan(&a.ID, &a.orbitID, &a.Name, &a.Endpoint, &a.sealed, &created, &updated, &a.Libraries); err != nil {
		return nil, err
	}
	a.HasKey = len(a.sealed) > 0
	a.CreatedAt, a.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
	return &a, nil
}

func (s *Service) externalAPI(ctx context.Context, orbitID, id string) (*ExternalAPI, error) {
	a, err := scanExternalAPI(s.db.R.QueryRowContext(ctx, externalSelect+` WHERE e.id = ? AND e.orbit_id = ?`, id, orbitID))
	return a, notFound(err)
}

// ListExternalAPIs returns the orbit's external knowledge APIs. Members may
// read the list (an editor picks one when creating an external library).
func (s *Service) ListExternalAPIs(ctx context.Context, orbitID, actor string) ([]ExternalAPI, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, externalSelect+` WHERE e.orbit_id = ? ORDER BY e.created_at`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ExternalAPI{}
	for rows.Next() {
		a, err := scanExternalAPI(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

func checkEndpoint(v string) (string, error) {
	v = strings.TrimSpace(v)
	u, err := url.Parse(v)
	switch {
	case v == "" || err != nil || u.Host == "":
		return "", validation("endpoint", "invalid", "the endpoint must be an http or https address")
	case u.Scheme != "http" && u.Scheme != "https":
		return "", validation("endpoint", "scheme", "use an http or https address")
	case u.User != nil:
		return "", validation("endpoint", "invalid", "put the key in the API key field, not in the address")
	case len(v) > 500:
		return "", validation("endpoint", "too_long", "the address is too long")
	}
	return v, nil
}

func (s *Service) sealExternalKey(ctx context.Context, orbitID, id, key string) ([]byte, error) {
	if s.ext == nil {
		return nil, errExternalOff
	}
	if key == "" {
		return nil, nil
	}
	dek, err := s.dek(ctx, orbitID)
	if err != nil {
		return nil, err
	}
	return s.ext.Keys.Encrypt(dek, []byte(key), externalAD(id))
}

func (s *Service) openExternalKey(ctx context.Context, a *ExternalAPI) (string, error) {
	if len(a.sealed) == 0 {
		return "", nil
	}
	dek, err := s.dek(ctx, a.orbitID)
	if err != nil {
		return "", err
	}
	b, err := s.ext.Keys.Decrypt(dek, a.sealed, externalAD(a.ID))
	if err != nil {
		return "", fmt.Errorf("open external api key: %w", err)
	}
	return string(b), nil
}

func cleanAPIName(v string) (string, error) {
	v = strings.Join(strings.Fields(v), " ")
	switch {
	case v == "":
		return "", validation("name", "required", "name is required")
	case utf8.RuneCountInString(v) > 80:
		return "", validation("name", "too_long", "name is longer than 80 characters")
	}
	return v, nil
}

// CreateExternalAPI adds an external knowledge API. Admins and above may.
func (s *Service) CreateExternalAPI(ctx context.Context, orbitID, actor string, in ExternalAPIInput) (*ExternalAPI, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, err
	}
	if s.ext == nil {
		return nil, errExternalOff
	}
	if in.Name == nil || in.Endpoint == nil {
		return nil, validation("name", "required", "name and endpoint are required")
	}
	name, err := cleanAPIName(*in.Name)
	if err != nil {
		return nil, err
	}
	endpoint, err := checkEndpoint(*in.Endpoint)
	if err != nil {
		return nil, err
	}
	var n int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM external_knowledge_apis WHERE orbit_id = ?`, orbitID).Scan(&n); err != nil {
		return nil, err
	}
	if n >= maxExternalAPIs {
		return nil, validation("name", "too_many", fmt.Sprintf("an orbit has at most %d external knowledge APIs", maxExternalAPIs))
	}
	id := uuid.Must(uuid.NewV7()).String()
	var sealed []byte
	if in.APIKey != nil {
		if sealed, err = s.sealExternalKey(ctx, orbitID, id, strings.TrimSpace(*in.APIKey)); err != nil {
			return nil, err
		}
	}
	now := s.opt.Now().UnixMilli()
	if _, err := s.db.W.ExecContext(ctx, `INSERT INTO external_knowledge_apis(id, orbit_id, name, endpoint, key_sealed, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, orbitID, name, endpoint, sealed, actor, now, now); err != nil {
		return nil, err
	}
	return s.externalAPI(ctx, orbitID, id)
}

// UpdateExternalAPI changes an API's name, endpoint or key.
func (s *Service) UpdateExternalAPI(ctx context.Context, orbitID, id, actor string, in ExternalAPIInput) (*ExternalAPI, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, err
	}
	if s.ext == nil {
		return nil, errExternalOff
	}
	a, err := s.externalAPI(ctx, orbitID, id)
	if err != nil {
		return nil, err
	}
	name, endpoint, sealed := a.Name, a.Endpoint, a.sealed
	if in.Name != nil {
		if name, err = cleanAPIName(*in.Name); err != nil {
			return nil, err
		}
	}
	if in.Endpoint != nil {
		if endpoint, err = checkEndpoint(*in.Endpoint); err != nil {
			return nil, err
		}
	}
	if in.APIKey != nil { // an empty key removes it
		if sealed, err = s.sealExternalKey(ctx, orbitID, id, strings.TrimSpace(*in.APIKey)); err != nil {
			return nil, err
		}
	}
	if _, err := s.db.W.ExecContext(ctx, `UPDATE external_knowledge_apis SET name = ?, endpoint = ?, key_sealed = ?, updated_at = ? WHERE id = ?`,
		name, endpoint, sealed, s.opt.Now().UnixMilli(), id); err != nil {
		return nil, err
	}
	return s.externalAPI(ctx, orbitID, id)
}

// DeleteExternalAPI removes an API. One that external libraries use is
// refused: the libraries would stop answering.
func (s *Service) DeleteExternalAPI(ctx context.Context, orbitID, id, actor string) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return err
	}
	a, err := s.externalAPI(ctx, orbitID, id)
	if err != nil {
		return err
	}
	if a.Libraries > 0 {
		return validation("api", "in_use", fmt.Sprintf("%d knowledge bases use this API; delete them first", a.Libraries))
	}
	_, err = s.db.W.ExecContext(ctx, `DELETE FROM external_knowledge_apis WHERE id = ? AND orbit_id = ?`, id, orbitID)
	return err
}

// --- the protocol ---

type extRecord struct {
	Content  string         `json:"content"`
	Score    float64        `json:"score"`
	Title    string         `json:"title"`
	Metadata map[string]any `json:"metadata"`
}

type extRequest struct {
	KnowledgeID    string       `json:"knowledge_id"`
	Query          string       `json:"query"`
	TopK           int          `json:"top_k"`
	ScoreThreshold float64      `json:"score_threshold"`
	MetadataFilter *meta.Filter `json:"metadata_filter,omitempty"`
}

func (s *Service) externalClientTimeout() time.Duration {
	if s.ext != nil && s.ext.Timeout > 0 {
		return s.ext.Timeout
	}
	return externalTimeout
}

// callExternal sends one query to an endpoint and returns its records.
// The status is the HTTP status of the reply, when there was one.
func (s *Service) callExternal(ctx context.Context, endpoint, key string, req extRequest) ([]extRecord, int, error) {
	if s.ext == nil {
		return nil, 0, errExternalOff
	}
	body, _ := json.Marshal(req)
	cctx, cancel := context.WithTimeout(ctx, s.externalClientTimeout())
	defer cancel()
	hr, err := http.NewRequestWithContext(cctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, 0, &ExternalError{Code: "external_unreachable", Message: "the endpoint address is not valid"}
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Accept", "application/json")
	if key != "" {
		hr.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := s.ext.Client.Do(hr)
	if err != nil {
		var ne net.Error
		switch {
		case egress.IsBlocked(err):
			return nil, 0, &ExternalError{Code: "egress_blocked", Message: "Mercury may not connect to this address: private networks are blocked unless private egress is allowed"}
		case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()):
			return nil, 0, &ExternalError{Code: "external_timeout", Message: fmt.Sprintf("the API did not answer within %d seconds", int(s.externalClientTimeout().Seconds()))}
		case ctx.Err() != nil:
			return nil, 0, ctx.Err()
		}
		return nil, 0, &ExternalError{Code: "external_unreachable", Message: "could not connect to the API"}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxExternalReply+1))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, resp.StatusCode, &ExternalError{Code: "external_timeout", Message: "the API stopped answering", Status: resp.StatusCode}
		}
		return nil, resp.StatusCode, &ExternalError{Code: "external_unreachable", Message: "the connection broke while reading the answer", Status: resp.StatusCode}
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, resp.StatusCode, &ExternalError{Code: "external_unauthorized", Message: "the API refused the key", Status: resp.StatusCode}
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return nil, resp.StatusCode, &ExternalError{Code: "external_error", Message: fmt.Sprintf("the API answered with status %d", resp.StatusCode), Status: resp.StatusCode}
	case len(raw) > maxExternalReply:
		return nil, resp.StatusCode, &ExternalError{Code: "external_bad_response", Message: "the answer is too large", Status: resp.StatusCode}
	}
	var reply struct {
		Records *[]extRecord `json:"records"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil || reply.Records == nil {
		return nil, resp.StatusCode, &ExternalError{Code: "external_bad_response", Message: `the answer is not {"records": [...]}`, Status: resp.StatusCode}
	}
	recs := (*reply.Records)[:min(len(*reply.Records), maxExternalRecs)]
	return recs, resp.StatusCode, nil
}

// ExternalCheckInput names what to check: a saved API (ID), or an endpoint
// and key typed in a form; fields left empty come from the saved API.
type ExternalCheckInput struct {
	ID          string `json:"id"`
	Endpoint    string `json:"endpoint"`
	APIKey      string `json:"api_key"`
	KnowledgeID string `json:"knowledge_id"`
}

// ExternalCheck is the outcome of a connection check.
type ExternalCheck struct {
	OK        bool   `json:"ok"`
	Status    int    `json:"status,omitempty"`
	LatencyMs int64  `json:"latency_ms"`
	Records   int    `json:"records"`
	Code      string `json:"code,omitempty"`
	Message   string `json:"message,omitempty"`
}

// CheckExternalAPI sends a test query and says whether the API answers as
// the protocol asks. A failure of the API is a result, not an error.
func (s *Service) CheckExternalAPI(ctx context.Context, orbitID, actor string, in ExternalCheckInput) (*ExternalCheck, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, err
	}
	if s.ext == nil {
		return nil, errExternalOff
	}
	endpoint, key := strings.TrimSpace(in.Endpoint), strings.TrimSpace(in.APIKey)
	if in.ID != "" {
		a, err := s.externalAPI(ctx, orbitID, in.ID)
		if err != nil {
			return nil, err
		}
		if endpoint == "" {
			endpoint = a.Endpoint
		}
		if key == "" {
			if key, err = s.openExternalKey(ctx, a); err != nil {
				return nil, err
			}
		}
	}
	endpoint, err := checkEndpoint(endpoint)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	recs, status, err := s.callExternal(ctx, endpoint, key, extRequest{KnowledgeID: in.KnowledgeID, Query: "connection check", TopK: 1})
	res := &ExternalCheck{Status: status, LatencyMs: time.Since(start).Milliseconds(), Records: len(recs)}
	if err != nil {
		var ee *ExternalError
		if !errors.As(err, &ee) {
			return nil, err
		}
		res.Code, res.Message = ee.Code, ee.Message
		return res, nil
	}
	res.OK = true
	return res, nil
}

// --- libraries ---

func (s *Service) checkBinding(ctx context.Context, orbitID string, b *ExternalBinding) error {
	if b == nil {
		return validation("external", "required", "choose an external knowledge API and the knowledge base id")
	}
	b.KnowledgeID = strings.TrimSpace(b.KnowledgeID)
	switch {
	case b.APIID == "":
		return validation("external.api_id", "required", "choose an external knowledge API")
	case b.KnowledgeID == "":
		return validation("external.knowledge_id", "required", "the knowledge base id is required")
	case utf8.RuneCountInString(b.KnowledgeID) > 200:
		return validation("external.knowledge_id", "too_long", "the knowledge base id is too long")
	case b.TopK < 0 || b.TopK > 20:
		return validation("external.top_k", "range", "top_k is between 1 and 20")
	case b.Threshold < 0 || b.Threshold > 1:
		return validation("external.score_threshold", "range", "the score threshold is between 0 and 1")
	}
	if b.TopK == 0 {
		b.TopK = DefaultSearch.TopK
	}
	if _, err := s.externalAPI(ctx, orbitID, b.APIID); err != nil {
		if errors.Is(err, identity.ErrNotFound) {
			return validation("external.api_id", "not_found", "external knowledge API not found")
		}
		return err
	}
	return nil
}

func (s *Service) checkExternalFields(in *LibraryInput) error {
	in.Name = strings.TrimSpace(in.Name)
	in.Description = strings.TrimSpace(in.Description)
	switch {
	case in.Name == "":
		return validation("name", "required", "name is required")
	case utf8.RuneCountInString(in.Name) > 80:
		return validation("name", "too_long", "name is longer than 80 characters")
	case utf8.RuneCountInString(in.Description) > 500:
		return validation("description", "too_long", "description is longer than 500 characters")
	}
	return nil
}

func (s *Service) createExternalLibrary(ctx context.Context, orbitID, actor string, in LibraryInput) (*Library, error) {
	if err := s.checkExternalFields(&in); err != nil {
		return nil, err
	}
	if err := s.checkBinding(ctx, orbitID, in.External); err != nil {
		return nil, err
	}
	cj, _ := json.Marshal(DefaultChunks)
	sj, _ := json.Marshal(DefaultSearch)
	ej, _ := json.Marshal(in.External)
	id := uuid.Must(uuid.NewV7()).String()
	now := s.opt.Now().UnixMilli()
	if _, err := s.db.W.ExecContext(ctx, `INSERT INTO libraries(id, orbit_id, name, description, embedding_model, chunk_json, search_json, kind, external_json, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, '', ?, ?, ?, ?, ?, ?, ?)`, id, orbitID, in.Name, in.Description, string(cj), string(sj), KindExternal, string(ej), actor, now, now); err != nil {
		return nil, err
	}
	return s.library(ctx, orbitID, id)
}

func (s *Service) updateExternalLibrary(ctx context.Context, orbitID, id, actor string, in LibraryInput) (*Library, error) {
	if err := s.checkExternalFields(&in); err != nil {
		return nil, err
	}
	if in.External == nil {
		old, err := s.library(ctx, orbitID, id)
		if err != nil {
			return nil, err
		}
		in.External = old.External
	}
	if err := s.checkBinding(ctx, orbitID, in.External); err != nil {
		return nil, err
	}
	ej, _ := json.Marshal(in.External)
	if _, err := s.db.W.ExecContext(ctx, `UPDATE libraries SET name = ?, description = ?, external_json = ?, updated_at = ? WHERE id = ?`,
		in.Name, in.Description, string(ej), s.opt.Now().UnixMilli(), id); err != nil {
		return nil, err
	}
	l, err := s.library(ctx, orbitID, id)
	if err == nil {
		s.opt.Notify(orbitID, "library.updated", l)
	}
	return l, err
}

// retrieveExternal asks each external library at once. A library that fails
// is reported in errs; the others are not held back. Hits come back in
// score order, not yet cut to the wanted number.
func (s *Service) retrieveExternal(ctx context.Context, libs []*Library, q Query) ([]Hit, []LibraryError) {
	type result struct {
		hits []Hit
		err  *LibraryError
	}
	results := make([]result, len(libs))
	var wg sync.WaitGroup
	for i, lib := range libs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hits, err := s.queryExternalLibrary(ctx, lib, q)
			if err != nil {
				le := &LibraryError{LibraryID: lib.ID, Code: "external_error", Message: err.Error()}
				var ee *ExternalError
				if errors.As(err, &ee) {
					le.Code, le.Message = ee.Code, ee.Message
				}
				s.opt.Log.Warn("external knowledge", "library", lib.ID, "code", le.Code, "err", err)
				results[i].err = le
				return
			}
			results[i].hits = hits
		}()
	}
	wg.Wait()
	var hits []Hit
	var errs []LibraryError
	for _, r := range results {
		hits = append(hits, r.hits...)
		if r.err != nil {
			errs = append(errs, *r.err)
		}
	}
	return hits, errs
}

func (s *Service) queryExternalLibrary(ctx context.Context, lib *Library, q Query) ([]Hit, error) {
	b := lib.External
	if b == nil {
		return nil, &ExternalError{Code: "external_error", Message: "the knowledge base is not bound to an API"}
	}
	api, err := s.externalAPI(ctx, lib.orbitID, b.APIID)
	if err != nil {
		if errors.Is(err, identity.ErrNotFound) {
			return nil, &ExternalError{Code: "external_error", Message: "the external knowledge API was deleted"}
		}
		return nil, err
	}
	if s.ext == nil {
		return nil, errExternalOff
	}
	key, err := s.openExternalKey(ctx, api)
	if err != nil {
		return nil, err
	}
	topK, threshold := b.TopK, b.Threshold
	if q.TopK > 0 {
		topK = q.TopK
	}
	if q.MinScore > 0 {
		threshold = q.MinScore
	}
	topK = min(max(topK, 1), 20)
	req := extRequest{KnowledgeID: b.KnowledgeID, Query: q.Text, TopK: topK, ScoreThreshold: threshold}
	if !q.Filter.Empty() {
		req.MetadataFilter = q.Filter
	}
	recs, _, err := s.callExternal(ctx, api.Endpoint, key, req)
	if err != nil {
		return nil, err
	}
	var hits []Hit
	for i, r := range recs {
		content := strings.TrimSpace(r.Content)
		if content == "" || r.Score < threshold {
			continue
		}
		title := strings.TrimSpace(r.Title)
		if title == "" {
			title = lib.Name
		}
		hits = append(hits, Hit{DocumentID: "ext:" + lib.ID, DocumentName: title, LibraryID: lib.ID, Position: i, Content: content,
			Score: r.Score, Meaning: r.Score, Metadata: r.Metadata, External: true})
	}
	return hits, nil
}

// markPartial notes failed libraries in a result.
func markPartial(res *SearchResult, errs []LibraryError) {
	if len(errs) > 0 {
		res.Errors = append(res.Errors, errs...)
		res.Partial = true
	}
}
