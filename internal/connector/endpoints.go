package connector

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"mercury/internal/identity"
)

// Plugin endpoints: a plugin's manifest may declare HTTP endpoints; an admin
// enables one and Mercury issues an unguessable address /x/{token}/... that
// outside services call. The request goes to the plugin's exported function
// endpoint_<name> (an Extism plugin) as JSON and the function answers with
// JSON; see docs/plugin-endpoints.md for the contract.

// Endpoint limits.
const (
	// MaxEndpointBody is the largest request body an endpoint accepts.
	MaxEndpointBody = 1 << 20
	// maxEndpointResponse is the largest response body the plugin may return.
	maxEndpointResponse   = 2 << 20
	maxEndpointsPerPlugin = 16
	maxEndpointCalls      = 100
	endpointTokenPrefix   = "ep_"
)

// PluginEndpoint is an endpoint a plugin declares.
type PluginEndpoint struct {
	Name        string `json:"name"`
	Method      string `json:"method"`
	Description string `json:"description,omitempty"`
}

var endpointNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// EndpointFunc is the exported function that handles the endpoint.
func EndpointFunc(name string) string { return "endpoint_" + name }

func checkPluginEndpoints(list []PluginEndpoint) error {
	if len(list) > maxEndpointsPerPlugin {
		return pluginInvalid("a plugin declares at most 16 endpoints")
	}
	seen := map[string]bool{}
	for i := range list {
		e := &list[i]
		e.Method = strings.ToUpper(strings.TrimSpace(e.Method))
		if e.Method == "" {
			e.Method = http.MethodPost
		}
		if !endpointNameRe.MatchString(e.Name) || seen[e.Name] {
			return pluginInvalid("endpoint names are unique: a lowercase letter, then lowercase letters, digits and _ (up to 40): " + short(e.Name, 40))
		}
		seen[e.Name] = true
		switch e.Method {
		case "GET", "POST", "PUT", "PATCH", "DELETE":
		default:
			return pluginInvalid("an endpoint method is GET, POST, PUT, PATCH or DELETE: " + short(e.Method, 20))
		}
		if utf8.RuneCountInString(e.Description) > 500 {
			return pluginInvalid("an endpoint description is at most 500 characters")
		}
	}
	return nil
}

// Errors Dispatch reports.
var (
	// ErrEndpointNotFound is for an unknown, disabled or removed endpoint.
	ErrEndpointNotFound = errors.New("no such endpoint")
	// ErrDebugEndpoint refuses to expose a debug plugin.
	ErrDebugEndpoint = errors.New("a debug plugin cannot expose endpoints")
)

// MethodError is returned for a request method the endpoint does not accept.
type MethodError struct{ Allow string }

func (e *MethodError) Error() string { return "this endpoint accepts " + e.Allow }

// EndpointState is a declared endpoint and whether it is enabled.
type EndpointState struct {
	ID            string `json:"id,omitempty"` // the endpoint's own ID, once enabled at least once
	ConnectorID   string `json:"connector_id"`
	ConnectorName string `json:"connector_name"`
	Name          string `json:"name"`
	Method        string `json:"method"`
	Description   string `json:"description,omitempty"`
	Enabled       bool   `json:"enabled"`
	// Token is the secret part of the address; the HTTP layer builds the URL.
	Token     string     `json:"-"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
	RotatedAt *time.Time `json:"rotated_at,omitempty"`
}

// msPtr is a time from milliseconds, nil for 0 ("never").
func msPtr(ms int64) *time.Time {
	if ms == 0 {
		return nil
	}
	t := time.UnixMilli(ms)
	return &t
}

func newEndpointToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return endpointTokenPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

func endpointAD(id string) []byte { return []byte("plugin-endpoint:" + id) }

type endpointRow struct {
	id, orbitID, connectorID, name string
	enabled                        bool
	enc                            []byte
	created, rotated               int64
}

const endpointCols = `id, orbit_id, connector_id, name, enabled, token_enc, created_at, rotated_at`

func scanEndpoint(r scanner) (*endpointRow, error) {
	var e endpointRow
	var en int64
	if err := r.Scan(&e.id, &e.orbitID, &e.connectorID, &e.name, &en, &e.enc, &e.created, &e.rotated); err != nil {
		return nil, err
	}
	e.enabled = en != 0
	return &e, nil
}

// pluginForEndpoints loads a plugin connector of the orbit that may expose endpoints.
func (s *Service) pluginForEndpoints(ctx context.Context, orbitID, id string) (*Connector, *PluginManifest, error) {
	c, err := s.load(ctx, orbitID, id)
	if err != nil {
		return nil, nil, err
	}
	if c.Kind != KindPlugin {
		return nil, nil, identity.ErrNotFound
	}
	if c.Config.DebugKey != "" {
		return nil, nil, ErrDebugEndpoint
	}
	m, err := pluginManifest(c)
	if err != nil {
		return nil, nil, err
	}
	return c, m, nil
}

func (s *Service) openToken(ctx context.Context, e *endpointRow) (string, error) {
	dek, err := s.dek(ctx, e.orbitID)
	if err != nil {
		return "", err
	}
	plain, err := s.keys.Decrypt(dek, e.enc, endpointAD(e.id))
	return string(plain), err
}

// Endpoints lists the endpoints the orbit's plugins declare, with their state.
// Endpoints a plugin no longer declares are forgotten. Admins only.
func (s *Service) Endpoints(ctx context.Context, orbitID, actor string) ([]EndpointState, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, err
	}
	s.purgeDebug(ctx, orbitID)
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+columns+` FROM connectors WHERE orbit_id = ? AND kind = 'plugin' ORDER BY created_at`, orbitID)
	if err != nil {
		return nil, err
	}
	var conns []*Connector
	for rows.Next() {
		c, err := scan(rows)
		if err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return nil, err
		}
		conns = append(conns, c)
	}
	_ = rows.Close()
	stored := map[string]*endpointRow{}
	erows, err := s.db.R.QueryContext(ctx, `SELECT `+endpointCols+` FROM plugin_endpoints WHERE orbit_id = ?`, orbitID)
	if err != nil {
		return nil, err
	}
	for erows.Next() {
		e, err := scanEndpoint(erows)
		if err != nil {
			_ = erows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return nil, err
		}
		stored[e.connectorID+"\x00"+e.name] = e
	}
	_ = erows.Close()
	out := []EndpointState{}
	declared := map[string]bool{}
	for _, c := range conns {
		if c.Config.DebugKey != "" || c.Plugin == nil {
			continue
		}
		for _, d := range c.Plugin.Endpoints {
			key := c.ID + "\x00" + d.Name
			declared[key] = true
			st := EndpointState{ConnectorID: c.ID, ConnectorName: c.Name, Name: d.Name, Method: d.Method, Description: d.Description}
			if e := stored[key]; e != nil {
				st.ID, st.Enabled = e.id, e.enabled
				st.CreatedAt, st.RotatedAt = msPtr(e.created), msPtr(e.rotated)
				if tok, err := s.openToken(ctx, e); err == nil {
					st.Token = tok
				}
			}
			out = append(out, st)
		}
	}
	for key, e := range stored {
		if !declared[key] {
			s.dropEndpoint(ctx, e.id)
		}
	}
	return out, nil
}

func (s *Service) dropEndpoint(ctx context.Context, id string) {
	_, _ = s.db.W.ExecContext(ctx, `DELETE FROM plugin_endpoint_calls WHERE endpoint_id = ?`, id)
	_, _ = s.db.W.ExecContext(ctx, `DELETE FROM ip_policy_apps WHERE app_id = ?`, id)
	_, _ = s.db.W.ExecContext(ctx, `DELETE FROM plugin_endpoints WHERE id = ?`, id)
}

// dropEndpoints removes every endpoint of a connector that is going away.
func (s *Service) dropEndpoints(ctx context.Context, connectorID string) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT id FROM plugin_endpoints WHERE connector_id = ?`, connectorID)
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
	for _, id := range ids {
		s.dropEndpoint(ctx, id)
	}
}

func (s *Service) endpointRow(ctx context.Context, orbitID, connectorID, name string) (*endpointRow, error) {
	e, err := scanEndpoint(s.db.R.QueryRowContext(ctx, `SELECT `+endpointCols+` FROM plugin_endpoints WHERE orbit_id = ? AND connector_id = ? AND name = ?`, orbitID, connectorID, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return e, err
}

func (s *Service) endpointState(c *Connector, d PluginEndpoint, e *endpointRow, tok string) *EndpointState {
	st := &EndpointState{ConnectorID: c.ID, ConnectorName: c.Name, Name: d.Name, Method: d.Method, Description: d.Description, Token: tok}
	if e != nil {
		st.ID, st.Enabled, st.CreatedAt, st.RotatedAt = e.id, e.enabled, msPtr(e.created), msPtr(e.rotated)
	}
	return st
}

func declaredEndpoint(m *PluginManifest, name string) (PluginEndpoint, bool) {
	for _, d := range m.Endpoints {
		if d.Name == name {
			return d, true
		}
	}
	return PluginEndpoint{}, false
}

// EnableEndpoint turns an endpoint on and returns its address token. An
// endpoint that was disabled comes back at the same address.
func (s *Service) EnableEndpoint(ctx context.Context, orbitID, actor, connectorID, name string) (*EndpointState, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, err
	}
	c, m, err := s.pluginForEndpoints(ctx, orbitID, connectorID)
	if err != nil {
		return nil, err
	}
	d, ok := declaredEndpoint(m, name)
	if !ok {
		return nil, identity.ErrNotFound
	}
	e, err := s.endpointRow(ctx, orbitID, connectorID, name)
	if err != nil {
		return nil, err
	}
	if e != nil {
		if !e.enabled {
			if _, err := s.db.W.ExecContext(ctx, `UPDATE plugin_endpoints SET enabled = 1 WHERE id = ?`, e.id); err != nil {
				return nil, err
			}
			e.enabled = true
		}
		tok, err := s.openToken(ctx, e)
		if err != nil {
			return nil, err
		}
		return s.endpointState(c, d, e, tok), nil
	}
	tok, err := newEndpointToken()
	if err != nil {
		return nil, err
	}
	id := uuid.Must(uuid.NewV7()).String()
	dek, err := s.dek(ctx, orbitID)
	if err != nil {
		return nil, err
	}
	enc, err := s.keys.Encrypt(dek, []byte(tok), endpointAD(id))
	if err != nil {
		return nil, err
	}
	now := s.now().UnixMilli()
	if _, err := s.db.W.ExecContext(ctx, `INSERT INTO plugin_endpoints(id, orbit_id, connector_id, name, enabled, token_hash, token_enc, created_by, created_at, rotated_at)
		VALUES (?, ?, ?, ?, 1, ?, ?, ?, ?, 0)`, id, orbitID, connectorID, name, hashKey(tok), enc, actor, now); err != nil {
		return nil, err
	}
	return s.endpointState(c, d, &endpointRow{id: id, enabled: true, created: now}, tok), nil
}

// DisableEndpoint turns an endpoint off: its address answers 404 until it is
// enabled again.
func (s *Service) DisableEndpoint(ctx context.Context, orbitID, actor, connectorID, name string) (*EndpointState, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, err
	}
	c, err := s.load(ctx, orbitID, connectorID)
	if err != nil {
		return nil, err
	}
	e, err := s.endpointRow(ctx, orbitID, connectorID, name)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, identity.ErrNotFound
	}
	if _, err := s.db.W.ExecContext(ctx, `UPDATE plugin_endpoints SET enabled = 0 WHERE id = ?`, e.id); err != nil {
		return nil, err
	}
	e.enabled = false
	d := PluginEndpoint{Name: name}
	if m, err := pluginManifest(c); err == nil {
		if x, ok := declaredEndpoint(m, name); ok {
			d = x
		}
	}
	tok, _ := s.openToken(ctx, e)
	return s.endpointState(c, d, e, tok), nil
}

// RotateEndpoint gives an endpoint a new address; the old one stops working.
func (s *Service) RotateEndpoint(ctx context.Context, orbitID, actor, connectorID, name string) (*EndpointState, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, err
	}
	c, m, err := s.pluginForEndpoints(ctx, orbitID, connectorID)
	if err != nil {
		return nil, err
	}
	d, ok := declaredEndpoint(m, name)
	if !ok {
		return nil, identity.ErrNotFound
	}
	e, err := s.endpointRow(ctx, orbitID, connectorID, name)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, identity.ErrNotFound
	}
	tok, err := newEndpointToken()
	if err != nil {
		return nil, err
	}
	dek, err := s.dek(ctx, orbitID)
	if err != nil {
		return nil, err
	}
	enc, err := s.keys.Encrypt(dek, []byte(tok), endpointAD(e.id))
	if err != nil {
		return nil, err
	}
	now := s.now().UnixMilli()
	if _, err := s.db.W.ExecContext(ctx, `UPDATE plugin_endpoints SET token_hash = ?, token_enc = ?, rotated_at = ? WHERE id = ?`, hashKey(tok), enc, now, e.id); err != nil {
		return nil, err
	}
	e.rotated = now
	return s.endpointState(c, d, e, tok), nil
}

// EndpointCall is one logged call of an endpoint.
type EndpointCall struct {
	ID         string    `json:"id"`
	Method     string    `json:"method"`
	Status     int       `json:"status"`
	DurationMS int64     `json:"duration_ms"`
	Size       int       `json:"size"`
	Error      string    `json:"error,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// EndpointCalls returns the latest calls of an orbit's endpoints, or of one
// endpoint when endpointID is not empty, newest first. Admins only.
func (s *Service) EndpointCalls(ctx context.Context, orbitID, actor, endpointID string, limit int) ([]EndpointCall, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > maxEndpointCalls {
		limit = 50
	}
	q := `SELECT id, method, status, duration_ms, size, error, created_at FROM plugin_endpoint_calls WHERE orbit_id = ?`
	args := []any{orbitID}
	if endpointID != "" {
		q += ` AND endpoint_id = ?`
		args = append(args, endpointID)
	}
	rows, err := s.db.R.QueryContext(ctx, q+` ORDER BY created_at DESC, id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []EndpointCall{}
	for rows.Next() {
		var c EndpointCall
		var at int64
		if err := rows.Scan(&c.ID, &c.Method, &c.Status, &c.DurationMS, &c.Size, &c.Error, &at); err != nil {
			return nil, err
		}
		c.CreatedAt = time.UnixMilli(at)
		out = append(out, c)
	}
	return out, rows.Err()
}

// EndpointRequest is an incoming call, as the HTTP layer read it.
type EndpointRequest struct {
	Method   string
	Path     string // the part after /x/{token}, starting with "/" ("/" when empty)
	Query    map[string][]string
	Headers  map[string]string // lower-case names
	Body     []byte
	RemoteIP string
}

// EndpointResponse is what the plugin answered.
type EndpointResponse struct {
	Status  int
	Headers map[string]string
	Body    []byte
}

// EndpointMeta says which endpoint a call went to, for the audit and the log.
type EndpointMeta struct {
	EndpointID  string
	OrbitID     string
	ConnectorID string
	Name        string
}

// EndpointLookup finds the endpoint of a token without running it; it tells
// the HTTP layer (rate limit, IP policy) whether the token is live.
func (s *Service) EndpointLookup(ctx context.Context, token string) (*EndpointMeta, error) {
	if !strings.HasPrefix(token, endpointTokenPrefix) || len(token) > 100 {
		return nil, ErrEndpointNotFound
	}
	var m EndpointMeta
	var en int64
	err := s.db.R.QueryRowContext(ctx, `SELECT id, orbit_id, connector_id, name, enabled FROM plugin_endpoints WHERE token_hash = ?`, hashKey(token)).
		Scan(&m.EndpointID, &m.OrbitID, &m.ConnectorID, &m.Name, &en)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && en == 0) {
		return nil, ErrEndpointNotFound
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// Dispatch runs the plugin function behind a token. The error is an
// ErrEndpointNotFound, a *MethodError, or a *Failure for a plugin that
// failed (timeout, crash); a plugin that answered, even with 5xx, is a response.
// Every call that reached a live endpoint is logged.
func (s *Service) Dispatch(ctx context.Context, token string, req EndpointRequest) (*EndpointResponse, *EndpointMeta, error) {
	meta, err := s.EndpointLookup(ctx, token)
	if err != nil {
		return nil, nil, err
	}
	c, m, err := s.pluginForEndpoints(ctx, meta.OrbitID, meta.ConnectorID)
	if err != nil {
		if errors.Is(err, ErrDebugEndpoint) || errors.Is(err, identity.ErrNotFound) {
			return nil, nil, ErrEndpointNotFound
		}
		return nil, nil, err
	}
	d, ok := declaredEndpoint(m, meta.Name)
	if !ok {
		return nil, nil, ErrEndpointNotFound
	}
	if req.Method != d.Method {
		return nil, meta, &MethodError{Allow: d.Method}
	}
	started := time.Now()
	resp, perr := s.runEndpoint(ctx, c, m, d, req)
	status, size, errText := http.StatusOK, 0, ""
	switch {
	case resp != nil:
		status, size = resp.Status, len(resp.Body)
		if resp.pluginErr != "" {
			errText = resp.pluginErr
		}
	case perr != nil:
		status, errText = http.StatusBadGateway, Describe(scrubErr(perr, c.secrets()))
		var f *Failure
		if errors.As(perr, &f) && f.Code == "plugin_timeout" {
			status = http.StatusGatewayTimeout
		}
	}
	s.recordEndpointCall(meta, req.Method, status, size, errText, time.Since(started))
	if perr != nil {
		return nil, meta, perr
	}
	return &resp.EndpointResponse, meta, nil
}

type endpointOutcome struct {
	EndpointResponse
	pluginErr string
}

func (s *Service) runEndpoint(ctx context.Context, c *Connector, m *PluginManifest, d PluginEndpoint, req EndpointRequest) (*endpointOutcome, error) {
	if err := s.open(ctx, c); err != nil {
		return nil, err
	}
	wasm, err := s.pluginWasm(c.Config.PluginSHA)
	if err != nil {
		return nil, err
	}
	path := req.Path
	if path == "" {
		path = "/"
	}
	input, err := json.Marshal(map[string]any{
		"endpoint": d.Name, "method": req.Method, "path": path, "query": nonNilQuery(req.Query),
		"headers": nonNilHeaders(req.Headers), "body_base64": base64.StdEncoding.EncodeToString(req.Body), "remote_ip": req.RemoteIP,
	})
	if err != nil {
		return nil, err
	}
	vals := pluginValues(c)
	res, err := s.plug.run(ctx, &pluginRun{
		wasm: wasm, sha: c.Config.PluginSHA, export: EndpointFunc(d.Name), input: input,
		tool: EndpointFunc(d.Name), toolInput: input, config: vals,
		pages:   m.Permissions.MaxMemoryPages,
		timeout: time.Duration(m.Permissions.TimeoutMS) * time.Millisecond,
		hosts:   m.Permissions.Hosts, client: s.plugClient,
	})
	if err != nil {
		return nil, err
	}
	if !res.extism {
		return nil, &Failure{Code: "plugin_invalid", Detail: "endpoints need an Extism plugin"}
	}
	if res.toolErr != "" {
		// The plugin reported an error: the caller learns nothing but the status.
		return &endpointOutcome{EndpointResponse: EndpointResponse{Status: http.StatusInternalServerError, Headers: map[string]string{"content-type": "application/json"},
			Body: []byte(`{"error":"plugin_error"}`)}, pluginErr: clipBytes(hideSecret(res.toolErr, c.secrets()), 500)}, nil
	}
	out, err := parseEndpointResponse(res.output)
	if err != nil {
		return &endpointOutcome{EndpointResponse: EndpointResponse{Status: http.StatusBadGateway, Headers: map[string]string{"content-type": "application/json"},
			Body: []byte(`{"error":"bad_plugin_response"}`)}, pluginErr: err.Error()}, nil
	}
	return &endpointOutcome{EndpointResponse: *out}, nil
}

func nonNilQuery(q map[string][]string) map[string][]string {
	if q == nil {
		return map[string][]string{}
	}
	return q
}

func nonNilHeaders(h map[string]string) map[string]string {
	if h == nil {
		return map[string]string{}
	}
	return h
}

// blockedResponseHeaders are never passed on from a plugin: they would let it
// set cookies on Mercury's address or break the framing.
var blockedResponseHeaders = map[string]bool{
	"set-cookie": true, "set-cookie2": true, "content-length": true, "transfer-encoding": true, "connection": true,
	"keep-alive": true, "upgrade": true, "trailer": true, "te": true, "content-security-policy": true,
	"x-frame-options": true, "strict-transport-security": true, "access-control-allow-origin": true,
	"access-control-allow-credentials": true,
}

func parseEndpointResponse(raw []byte) (*EndpointResponse, error) {
	var in struct {
		Status     int               `json:"status"`
		Headers    map[string]string `json:"headers"`
		Body       string            `json:"body"`
		BodyBase64 string            `json:"body_base64"`
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("the plugin returned nothing")
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, errors.New("the plugin did not return JSON like {\"status\", \"headers\", \"body\"}")
	}
	if in.Status == 0 {
		in.Status = http.StatusOK
	}
	if in.Status < 200 || in.Status > 599 {
		return nil, errors.New("the plugin's status must be between 200 and 599")
	}
	out := &EndpointResponse{Status: in.Status, Headers: map[string]string{}}
	switch {
	case in.BodyBase64 != "":
		b, err := base64.StdEncoding.DecodeString(in.BodyBase64)
		if err != nil {
			return nil, errors.New("body_base64 is not valid base64")
		}
		out.Body = b
	default:
		out.Body = []byte(in.Body)
	}
	if len(out.Body) > maxEndpointResponse {
		return nil, errors.New("the plugin's body is larger than 2 MB")
	}
	if status := in.Status; status == 204 || status == 304 {
		out.Body = nil
	}
	for k, v := range in.Headers {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "" || blockedResponseHeaders[lk] || strings.ContainsAny(k+v, "\r\n\x00") || len(v) > 4096 || len(out.Headers) >= 32 {
			continue
		}
		out.Headers[lk] = v
	}
	return out, nil
}

func (s *Service) recordEndpointCall(m *EndpointMeta, method string, status, size int, errText string, took time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.db.W.ExecContext(ctx, `INSERT INTO plugin_endpoint_calls(id, endpoint_id, orbit_id, method, status, duration_ms, error, size, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		uuid.Must(uuid.NewV7()).String(), m.EndpointID, m.OrbitID, method, status, took.Milliseconds(), clipBytes(errText, 500), size, s.now().UnixMilli()); err != nil {
		s.log.Warn("endpoint call not logged", "err", err)
		return
	}
	_, _ = s.db.W.ExecContext(ctx, `DELETE FROM plugin_endpoint_calls WHERE endpoint_id = ? AND id NOT IN
		(SELECT id FROM plugin_endpoint_calls WHERE endpoint_id = ? ORDER BY created_at DESC, id DESC LIMIT ?)`, m.EndpointID, m.EndpointID, maxEndpointCalls)
}
