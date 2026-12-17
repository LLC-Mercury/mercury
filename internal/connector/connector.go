// Package connector gives agents tools: built-in ones (time, calculator,
// reading a web page, HTTP requests), any API described by OpenAPI, MCP
// servers, web search services and the orbit's own published flows. Every
// outbound call goes through the egress client, so tools cannot reach the
// private network unless allowed.
package connector

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"mercury/internal/egress"
	"mercury/internal/identity"
	"mercury/internal/secrets"
	"mercury/internal/store"
)

// Kinds of stored connectors.
const (
	KindOpenAPI   = "openapi"
	KindMCP       = "mcp"
	KindMCPStdio  = "mcp-stdio"
	KindWebSearch = "web_search"
	KindFlow      = "flow"
	// KindPlugin is declared in plugin.go.
	// Builtin is the ID of the always-present set of built-in tools.
	Builtin = "builtin"
)

// Roles tells the caller's role in an orbit.
type Roles interface {
	Role(ctx context.Context, orbitID, accountID string) (string, error)
}

var rank = map[string]int{identity.RoleViewer: 1, identity.RoleEditor: 2, identity.RoleAdmin: 3, identity.RoleOwner: 4}

// Tool is one action a connector offers.
type Tool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
	// ReadOnly is set for tools that only read: GET operations, MCP tools
	// marked readOnlyHint, and most built-ins.
	ReadOnly bool `json:"read_only,omitempty"`
	// Off is set for tools people turned off; agents never see them.
	Off bool `json:"off,omitempty"`

	// How an OpenAPI operation is called.
	Method string     `json:"method,omitempty"`
	Server string     `json:"server,omitempty"` // when the operation names its own server
	Path   string     `json:"path,omitempty"`
	Params []apiParam `json:"params,omitempty"`
	Body   string     `json:"body,omitempty"` // request body media type
}

// Config holds a connector's non-secret settings.
type Config struct {
	// URL is the MCP endpoint, or the API base URL that overrides the spec's servers.
	URL string `json:"url,omitempty"`
	// SpecURL is where the OpenAPI document was imported from.
	SpecURL string `json:"spec_url,omitempty"`
	// Auth is how the secret is sent: none, bearer, header, query or basic;
	// an MCP server may also use oauth (sign-in through the server's own
	// authorization server).
	Auth     string `json:"auth"`
	AuthName string `json:"auth_name,omitempty"` // header or query parameter name
	Username string `json:"username,omitempty"`  // basic auth
	// Search is the web search service: tavily or brave.
	Search string `json:"search,omitempty"`
	// FlowID is the flow a flow connector runs.
	FlowID string `json:"flow_id,omitempty"`
	// OAuthClientID is a client registered by hand with the authorization
	// server (a public client, PKCE); empty means Mercury registers itself.
	OAuthClientID string `json:"oauth_client_id,omitempty"`
	// OAuthScope overrides the scope the server asks for.
	OAuthScope string `json:"oauth_scope,omitempty"`
	// Command, Args and EnvNames describe an mcp-stdio connector: Command is
	// one of the commands the instance allows, the values of the environment
	// variables named in EnvNames are secrets, sealed with the connector.
	Command  string   `json:"command,omitempty"`
	Args     []string `json:"args,omitempty"`
	EnvNames []string `json:"env_names,omitempty"`
	// PluginSHA is the sha256 of the plugin's .wasm file, PluginSize its size;
	// ConfigKeys names the plugin settings that have a value (the values are sealed).
	PluginSHA  string   `json:"plugin_sha,omitempty"`
	PluginSize int64    `json:"plugin_size,omitempty"`
	ConfigKeys []string `json:"config_keys,omitempty"`
	// DebugKey is the ID of the debug key a debug plugin was uploaded with;
	// empty for a normal connector (see debug.go).
	DebugKey string `json:"debug_key,omitempty"`
}

// Connector is a stored connector as people see it.
type Connector struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Config      Config `json:"config"`
	HasSecret   bool   `json:"has_secret"`
	SecretHint  string `json:"secret_hint,omitempty"`
	Tools       []Tool `json:"tools"`
	// Plugin is the manifest of a plugin connector.
	Plugin *PluginManifest `json:"plugin,omitempty"`
	// Debug marks a plugin uploaded with a debug key (see debug.go).
	Debug bool `json:"debug,omitempty"`
	// OAuth is the sign-in state of an MCP server that signs in with OAuth.
	OAuth     *OAuthStatus `json:"oauth,omitempty"`
	Error     string       `json:"error,omitempty"`
	CheckedAt time.Time    `json:"checked_at"`
	CreatedAt time.Time    `json:"created_at"`
	UpdatedAt time.Time    `json:"updated_at"`

	orbitID string
	spec    string
	secret  string
	// flowErr is why a flow connector's flow cannot run right now.
	flowErr error
}

// Input creates or changes a connector.
type Input struct {
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Config      Config `json:"config"`
	Spec        string `json:"spec"`
	// Secret: nil keeps the stored one, "" removes it.
	Secret *string `json:"secret"`
	// Off lists tool names to turn off.
	Off []string `json:"off"`
	// FlowID may be given here instead of in Config.
	FlowID string `json:"flow_id,omitempty"`
	// Env holds the environment variables of an mcp-stdio connector: nil
	// keeps the stored ones, an empty map removes them. Values are secrets.
	Env map[string]string `json:"env,omitempty"`
}

// Failure is a connector that could not be reached or understood; Code is
// shown to people, Detail is the server's own words.
type Failure struct {
	Code   string
	Detail string
}

func (f *Failure) Error() string {
	if f.Detail == "" {
		return f.Code
	}
	return f.Code + ": " + f.Detail
}

func fail(code, format string, a ...any) *Failure {
	return &Failure{Code: code, Detail: fmt.Sprintf(format, a...)}
}

// Options configure the service.
type Options struct {
	Log *slog.Logger
	Now func() time.Time
	// Public sends requests to addresses the model chooses (read_page,
	// http_request). It must never reach private networks, whatever the
	// server allows for connectors people set up; nil means a strict
	// egress client.
	Public *http.Client
	// Flows runs the orbit's published flows for flow connectors; nil
	// leaves flow connectors unavailable.
	Flows FlowRunner
	// PublicURL is Mercury's own address, which the OAuth callback hangs on.
	PublicURL string
	// Stdio turns on local MCP servers (processes); see StdioOptions.
	Stdio StdioOptions
	// Plugins turns on WASM plugins; see PluginOptions.
	Plugins PluginOptions
}

// Service stores connectors and runs their tools.
type Service struct {
	db     *store.DB
	keys   *secrets.Keyring
	roles  Roles
	client *http.Client
	public *http.Client
	log    *slog.Logger
	now    func() time.Time
	mcp    *mcpPool
	stdio  *stdioPool
	flows  FlowRunner

	plug       *pluginRT
	plugDir    string
	plugClient *http.Client

	publicURL string
}

// New builds the service. client must be the egress client.
func New(db *store.DB, keys *secrets.Keyring, roles Roles, client *http.Client, opt Options) *Service {
	if opt.Log == nil {
		opt.Log = slog.New(slog.DiscardHandler)
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Public == nil {
		opt.Public = egress.NewClient(egress.Options{})
	}
	svc := &Service{db: db, keys: keys, roles: roles, client: client, public: opt.Public, log: opt.Log, now: opt.Now, mcp: newMCPPool(),
		flows: opt.Flows, publicURL: opt.PublicURL, stdio: newStdioPool(opt.Stdio, opt.Log)}
	if opt.Plugins.Dir != "" {
		svc.plug, svc.plugDir, svc.plugClient = newPluginRT(opt.Plugins.Concurrency), opt.Plugins.Dir, opt.Plugins.Client
		if svc.plugClient == nil {
			svc.plugClient = opt.Public
		}
	}
	return svc
}

// Close ends open MCP sessions and stops local MCP servers.
func (s *Service) Close() {
	s.mcp.closeAll()
	s.stdio.closeAll()
	if s.plug != nil {
		s.plug.close(context.Background())
	}
}

// dropClient forgets the open session or process of a connector.
func (s *Service) dropClient(id string) {
	s.mcp.drop(id)
	s.stdio.drop(id)
}

func (s *Service) require(ctx context.Context, orbitID, actor, min string) error {
	role, err := s.roles.Role(ctx, orbitID, actor)
	if err != nil {
		return err
	}
	if rank[role] < rank[min] {
		return identity.ErrForbidden
	}
	return nil
}

func validation(field, reason, msg string) error {
	return &identity.ValidationError{Field: field, Reason: reason, Message: msg}
}

// List returns the built-in tools first, then the orbit's connectors.
func (s *Service) List(ctx context.Context, orbitID, actor string) ([]Connector, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	s.purgeDebug(ctx, orbitID)
	out := []Connector{builtinConnector()}
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+columns+` FROM connectors WHERE orbit_id = ? ORDER BY created_at`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		c, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()
	for i := range out {
		if out[i].Kind == KindFlow {
			s.syncFlow(ctx, &out[i])
		}
	}
	return out, nil
}

// Get returns one connector.
func (s *Service) Get(ctx context.Context, orbitID, actor, id string) (*Connector, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if id == Builtin {
		c := builtinConnector()
		return &c, nil
	}
	c, err := s.load(ctx, orbitID, id)
	if err == nil && c.Kind == KindFlow {
		s.syncFlow(ctx, c)
	}
	return c, err
}

const columns = `id, orbit_id, kind, name, description, config_json, spec, enc_auth, auth_hint, tools_json, off_json, checked_at, error, created_at, updated_at`

type scanner interface{ Scan(...any) error }

func scan(r scanner) (*Connector, error) {
	var c Connector
	var cfg, tools, off string
	var enc []byte
	var checked, created, updated int64
	if err := r.Scan(&c.ID, &c.orbitID, &c.Kind, &c.Name, &c.Description, &cfg, &c.spec, &enc, &c.SecretHint,
		&tools, &off, &checked, &c.Error, &created, &updated); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(cfg), &c.Config)
	_ = json.Unmarshal([]byte(tools), &c.Tools)
	var offList []string
	_ = json.Unmarshal([]byte(off), &offList)
	for i := range c.Tools {
		c.Tools[i].Off = contains(offList, c.Tools[i].Name)
	}
	if c.Tools == nil {
		c.Tools = []Tool{}
	}
	c.HasSecret = len(enc) > 0
	if c.HasSecret {
		c.secret = string(enc) // still sealed; see open
	}
	c.OAuth = c.oauthStatus()
	c.Debug = c.Config.DebugKey != ""
	if c.Kind == KindPlugin && c.spec != "" {
		c.Plugin, _ = ParsePluginManifest([]byte(c.spec))
	}
	c.CheckedAt = time.UnixMilli(checked)
	c.CreatedAt = time.UnixMilli(created)
	c.UpdatedAt = time.UnixMilli(updated)
	return &c, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Lookup returns a connector without checking roles, for code that already did.
func (s *Service) Lookup(ctx context.Context, orbitID, id string) (*Connector, error) {
	return s.load(ctx, orbitID, id)
}

func (s *Service) load(ctx context.Context, orbitID, id string) (*Connector, error) {
	c, err := scan(s.db.R.QueryRowContext(ctx, `SELECT `+columns+` FROM connectors WHERE id = ? AND orbit_id = ?`, id, orbitID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, identity.ErrNotFound
	}
	return c, err
}

func (s *Service) dek(ctx context.Context, orbitID string) ([]byte, error) {
	var dek []byte
	err := s.db.R.QueryRowContext(ctx, `SELECT wrapped_dek FROM secrets_keys WHERE orbit_id = ?`, orbitID).Scan(&dek)
	if err != nil {
		return nil, fmt.Errorf("orbit data key: %w", err)
	}
	return dek, nil
}

func secretAD(id string) []byte { return []byte("connector:" + id) }

// open decrypts the connector's secret in place.
func (s *Service) open(ctx context.Context, c *Connector) error {
	if !c.HasSecret {
		c.secret = ""
		return nil
	}
	dek, err := s.dek(ctx, c.orbitID)
	if err != nil {
		return err
	}
	plain, err := s.keys.Decrypt(dek, []byte(c.secret), secretAD(c.ID))
	if err != nil {
		return err
	}
	c.secret = string(plain)
	return nil
}

func hint(secret string) string {
	if utf8.RuneCountInString(secret) < 12 {
		return ""
	}
	return secret[len(secret)-4:]
}

// Create checks a new connector by reaching it and stores it with its tools.
func (s *Service) Create(ctx context.Context, orbitID, actor string, in Input) (*Connector, error) {
	if err := s.requireManage(ctx, orbitID, actor, in.Kind); err != nil {
		return nil, err
	}
	c := &Connector{ID: uuid.Must(uuid.NewV7()).String(), orbitID: orbitID, Kind: in.Kind}
	if err := s.apply(c, in, true); err != nil {
		return nil, err
	}
	if c.Config.Auth == "oauth" {
		// Nothing to reach before the sign-in; the console sends the admin
		// there right after creating.
		c.Error = signInFailure().Error()
		c.Tools = []Tool{}
	} else if err := s.check(ctx, c); err != nil {
		s.dropClient(c.ID) // a failed create must not leave a client in the pool
		return nil, err
	}
	now := s.now()
	c.CreatedAt, c.UpdatedAt, c.CheckedAt = now, now, now
	enc, err := s.seal(ctx, c)
	if err != nil {
		s.dropClient(c.ID)
		return nil, err
	}
	cfg, _ := json.Marshal(c.Config)
	tools, _ := json.Marshal(stripOff(c.Tools))
	off, _ := json.Marshal(offNames(c.Tools))
	_, err = s.db.W.ExecContext(ctx, `INSERT INTO connectors(id, orbit_id, kind, name, description, config_json, spec, enc_auth, auth_hint, tools_json, off_json, checked_at, error, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, c.ID, orbitID, c.Kind, c.Name, c.Description, string(cfg), c.spec, enc, c.SecretHint,
		string(tools), string(off), now.UnixMilli(), c.Error, actor, now.UnixMilli(), now.UnixMilli())
	if err != nil {
		s.dropClient(c.ID)
		return nil, err
	}
	c.OAuth = c.oauthStatus()
	return c, nil
}

// Update changes a connector. Changing the address, spec or secret checks it again;
// turning tools on and off does not.
func (s *Service) Update(ctx context.Context, orbitID, actor, id string, in Input) (*Connector, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	c, err := s.load(ctx, orbitID, id)
	if err != nil {
		return nil, err
	}
	if err := s.requireManage(ctx, orbitID, actor, c.Kind); err != nil {
		return nil, err
	}
	if c.Config.DebugKey != "" {
		return nil, validation("connector", "debug_plugin", "a debug plugin is replaced by uploading a new build with mercuryctl")
	}
	if err := s.open(ctx, c); err != nil {
		return nil, err
	}
	before := c.Config
	beforeSpec, beforeSecret := c.spec, c.secret
	in.Kind = c.Kind
	if err := s.apply(c, in, false); err != nil {
		return nil, err
	}
	if c.Config.Auth == "oauth" && c.Config.URL != before.URL {
		c.secret = "" // tokens belong to the server they were issued for
		c.Error = signInFailure().Error()
	}
	if in.Secret == nil && in.Env == nil && c.secret != "" && c.Config.Auth != "oauth" && (c.Config.URL != before.URL || c.Config.Command != before.Command || c.Config.SpecURL != before.SpecURL ||
		c.Config.Auth != before.Auth || c.Config.AuthName != before.AuthName || c.Config.Username != before.Username) {
		// The stored secret must not follow a new address or a new place to put it:
		// an admin who never saw it could point the connector at their own server.
		return nil, validation("secret", "reenter", "the address or sign-in settings changed: enter the key or token again")
	}
	changed := !sameConfig(c.Config, before) || c.spec != beforeSpec || c.secret != beforeSecret
	if changed && c.Config.Auth == "oauth" && c.secret == "" {
		changed = false // nothing to reach until the admin signs in
		c.Tools, c.CheckedAt = []Tool{}, s.now()
	}
	if changed {
		if err := s.check(ctx, c); err != nil {
			s.dropClient(c.ID)
			return nil, err
		}
		c.CheckedAt = s.now()
		c.Error = ""
	}
	c.UpdatedAt = s.now()
	enc, err := s.seal(ctx, c)
	if err != nil {
		return nil, err
	}
	cfg, _ := json.Marshal(c.Config)
	tools, _ := json.Marshal(stripOff(c.Tools))
	off, _ := json.Marshal(offNames(c.Tools))
	// A signed-in connector keeps the token set in the database: a refresh
	// may have replaced it since it was read here.
	keepAuth := c.Config.Auth == "oauth" && c.secret != ""
	_, err = s.db.W.ExecContext(ctx, `UPDATE connectors SET name = ?, description = ?, config_json = ?, spec = ?,
		enc_auth = CASE WHEN ? THEN enc_auth ELSE ? END, auth_hint = CASE WHEN ? THEN auth_hint ELSE ? END,
		tools_json = ?, off_json = ?, checked_at = ?, error = ?, updated_at = ? WHERE id = ?`, c.Name, c.Description, string(cfg), c.spec,
		keepAuth, enc, keepAuth, c.SecretHint,
		string(tools), string(off), c.CheckedAt.UnixMilli(), c.Error, c.UpdatedAt.UnixMilli(), c.ID)
	if err != nil {
		return nil, err
	}
	s.dropClient(c.ID)
	if before.PluginSHA != "" && before.PluginSHA != c.Config.PluginSHA {
		s.gcPlugin(ctx, before.PluginSHA)
	}
	c.OAuth = c.oauthStatus()
	return c, nil
}

// sameConfig compares two configs (Config holds a slice, so == does not work).
func sameConfig(a, b Config) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return bytes.Equal(ja, jb)
}

// Refresh reaches the connector again and updates its tool list.
func (s *Service) Refresh(ctx context.Context, orbitID, actor, id string) (*Connector, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, err
	}
	c, err := s.load(ctx, orbitID, id)
	if err != nil {
		return nil, err
	}
	if err := s.open(ctx, c); err != nil {
		return nil, err
	}
	off := offNames(c.Tools)
	s.dropClient(c.ID)
	oldSpec, oldTools := c.spec, c.Tools
	if c.Kind == KindOpenAPI && c.Config.SpecURL != "" {
		c.spec = "" // fetch the published document again
	}
	checkErr := s.check(ctx, c)
	c.Error = ""
	if checkErr != nil {
		// Keep what worked before; the error tells people what broke.
		c.Error, c.spec, c.Tools = checkErr.Error(), oldSpec, oldTools
	}
	for i := range c.Tools {
		// A flow's one tool keeps its switch even when the flow was renamed.
		c.Tools[i].Off = contains(off, c.Tools[i].Name) || (c.Kind == KindFlow && len(off) > 0)
	}
	c.CheckedAt = s.now()
	tools, _ := json.Marshal(stripOff(c.Tools))
	if c.Kind == KindFlow {
		off = offNames(c.Tools) // the tool may have a new name
	}
	offJSON, _ := json.Marshal(off)
	if _, err := s.db.W.ExecContext(ctx, `UPDATE connectors SET tools_json = ?, off_json = ?, spec = ?, checked_at = ?, error = ? WHERE id = ?`,
		string(tools), string(offJSON), c.spec, c.CheckedAt.UnixMilli(), c.Error, c.ID); err != nil {
		return nil, err
	}
	c.OAuth = c.oauthStatus()
	if checkErr != nil {
		return c, checkErr
	}
	return c, nil
}

// Delete removes a connector. Assistants that used it lose its tools.
// Its plugin endpoints, debug calls and install record go with it.
//
// Deletion rule: nothing may keep pointing at what is deleted here. Tables
// with one kind of parent have ON DELETE CASCADE; columns that name an app
// (an assistant or a flow) are cleared by delete triggers (migrations 0011,
// 0110); files in blob storage are removed by the caller after the commit.
// storetest.Leftovers checks the whole schema for this.
func (s *Service) Delete(ctx context.Context, orbitID, actor, id string) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return err
	}
	var sha string
	if old, err := s.load(ctx, orbitID, id); err == nil {
		if err := s.requireManage(ctx, orbitID, actor, old.Kind); err != nil {
			return err
		}
		if old.Kind == KindPlugin {
			sha = old.Config.PluginSHA
		}
	} else if errors.Is(err, identity.ErrNotFound) {
		if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
			return err
		}
	} else {
		return err
	}
	if sha != "" {
		s.dropEndpoints(ctx, id) // before the connector, which the endpoints refer to
	}
	res, err := s.db.W.ExecContext(ctx, `DELETE FROM connectors WHERE id = ? AND orbit_id = ?`, id, orbitID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return identity.ErrNotFound
	}
	s.gcPlugin(ctx, sha)
	s.dropClient(id)
	return nil
}

func stripOff(tools []Tool) []Tool {
	out := make([]Tool, len(tools))
	for i, t := range tools {
		t.Off = false
		out[i] = t
	}
	return out
}

func offNames(tools []Tool) []string {
	out := []string{}
	for _, t := range tools {
		if t.Off {
			out = append(out, t.Name)
		}
	}
	return out
}

func (s *Service) seal(ctx context.Context, c *Connector) ([]byte, error) {
	if c.secret == "" {
		c.HasSecret, c.SecretHint = false, ""
		return nil, nil
	}
	dek, err := s.dek(ctx, c.orbitID)
	if err != nil {
		return nil, err
	}
	enc, err := s.keys.Encrypt(dek, []byte(c.secret), secretAD(c.ID))
	if err != nil {
		return nil, err
	}
	c.HasSecret, c.SecretHint = true, hint(c.secret)
	if c.Config.Auth == "oauth" || c.Kind == KindMCPStdio || c.Kind == KindPlugin {
		c.SecretHint = "" // a JSON document: its last characters say nothing useful
	}
	return enc, nil
}

// apply validates input onto c. The secret, if given, replaces the stored one.
func (s *Service) apply(c *Connector, in Input, creating bool) error {
	name := strings.TrimSpace(in.Name)
	if name == "" && c.Kind == KindFlow {
		name = c.Name // when creating, check names it after the flow
	}
	if (name == "" && (c.Kind != KindFlow || !creating)) || utf8.RuneCountInString(name) > 80 {
		return validation("name", "required", "name is required, at most 80 characters")
	}
	c.Name = name
	if utf8.RuneCountInString(in.Description) > 500 {
		return validation("description", "too_long", "description is at most 500 characters")
	}
	c.Description = strings.TrimSpace(in.Description)
	prevSecret := c.secret
	if in.Secret != nil {
		sec := strings.TrimSpace(*in.Secret)
		if len(sec) > 8192 {
			return validation("secret", "too_long", "secret is too long")
		}
		c.secret = sec
	}
	cfg := in.Config
	if c.Kind == KindFlow {
		// A flow runs inside Mercury: no address and no secret.
		if in.FlowID != "" {
			cfg.FlowID = in.FlowID
		}
		cfg = Config{Auth: "none", FlowID: strings.TrimSpace(cfg.FlowID)}
		c.secret = ""
	}
	if c.Kind == KindMCPStdio {
		// A local server has no address and no sign-in; its secrets are the
		// environment variables, handled below.
		cfg.URL, cfg.SpecURL, cfg.Auth, cfg.AuthName, cfg.Username = "", "", "none", "", ""
		c.secret = prevSecret
	}
	if c.Kind == KindPlugin {
		// A plugin has no address and no sign-in; its settings are sealed
		// with the connector (see applyPlugin).
		cfg = Config{Auth: "none", PluginSHA: cfg.PluginSHA}
		c.secret = prevSecret
	}
	cfg.URL = strings.TrimSpace(cfg.URL)
	cfg.SpecURL = strings.TrimSpace(cfg.SpecURL)
	cfg.AuthName = strings.TrimSpace(cfg.AuthName)
	cfg.Username = strings.TrimSpace(cfg.Username)
	if cfg.Auth == "" {
		cfg.Auth = "none"
		if c.secret != "" {
			cfg.Auth = "bearer"
		}
	}
	switch cfg.Auth {
	case "none", "bearer", "basic":
	case "oauth":
		if c.Kind != KindMCP {
			return validation("auth", "invalid", "signing in with OAuth is for MCP servers")
		}
		// Tokens come only from the sign-in, never from a form.
		c.secret = ""
		if _, ok := parseOAuthState(prevSecret); ok {
			c.secret = prevSecret
		}
		cfg.OAuthClientID = strings.TrimSpace(cfg.OAuthClientID)
		cfg.OAuthScope = strings.TrimSpace(cfg.OAuthScope)
		if len(cfg.OAuthClientID) > 300 || len(cfg.OAuthScope) > 500 {
			return validation("oauth_client_id", "too_long", "the client ID or scope is too long")
		}
	case "header", "query":
		if cfg.AuthName == "" || len(cfg.AuthName) > 100 {
			return validation("auth_name", "required", "name the header or query parameter that carries the key")
		}
	default:
		return validation("auth", "invalid", "auth is none, bearer, header, query or basic")
	}
	if cfg.Auth != "oauth" {
		cfg.OAuthClientID, cfg.OAuthScope = "", ""
		if _, ok := parseOAuthState(c.secret); ok {
			c.secret = "" // never send a token set as a plain secret
		}
	}
	if cfg.Auth != "none" && cfg.Auth != "oauth" && c.secret == "" && c.Kind != KindMCPStdio {
		return validation("secret", "required", "enter the key or token")
	}
	for _, u := range []string{cfg.URL, cfg.SpecURL} {
		if u == "" {
			continue
		}
		pu, err := url.Parse(u)
		if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
			return validation("url", "invalid", "use an http or https address")
		}
	}
	switch c.Kind {
	case KindMCP:
		if cfg.URL == "" {
			return validation("url", "required", "enter the MCP server address")
		}
	case KindMCPStdio:
		if err := s.applyStdio(c, &cfg, in, prevSecret); err != nil {
			return err
		}
	case KindPlugin:
		if err := s.applyPlugin(c, &cfg, in, prevSecret, creating); err != nil {
			return err
		}
	case KindOpenAPI:
		spec := strings.TrimSpace(in.Spec)
		if spec != "" || creating {
			if spec == "" && cfg.SpecURL == "" {
				return validation("spec", "required", "paste the OpenAPI document or give its address")
			}
			if len(spec) > maxSpec {
				return validation("spec", "too_long", "the OpenAPI document is larger than 5 MB")
			}
			if spec != "" {
				c.spec = spec
			}
		}
	case KindWebSearch:
		if cfg.Search != "tavily" && cfg.Search != "brave" {
			return validation("search", "invalid", "choose tavily or brave")
		}
		if c.secret == "" {
			return validation("secret", "required", "enter the search service key")
		}
		cfg.Auth = "none" // the service knows where its key goes
	case KindFlow:
		if cfg.FlowID == "" {
			return validation("flow_id", "required", "choose a flow")
		}
	default:
		return validation("kind", "invalid", "kind is openapi, mcp, mcp-stdio, web_search, flow or plugin")
	}
	c.Config = cfg
	if in.Off != nil {
		for i := range c.Tools {
			c.Tools[i].Off = contains(in.Off, c.Tools[i].Name)
		}
	}
	return nil
}

// check reaches the connector and fills its tool list, keeping Off flags by name.
func (s *Service) check(ctx context.Context, c *Connector) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	off := offNames(c.Tools)
	var tools []Tool
	var err error
	switch c.Kind {
	case KindOpenAPI:
		if c.spec == "" {
			if c.spec, err = s.fetchSpec(ctx, c.Config.SpecURL); err != nil {
				return err
			}
		}
		var doc *apiDoc
		if doc, err = parseOpenAPI([]byte(c.spec)); err != nil {
			return err
		}
		if _, err = doc.baseURL(c.Config); err != nil {
			return err
		}
		tools = doc.tools
	case KindMCP, KindMCPStdio:
		tools, err = s.mcpTools(ctx, c)
	case KindWebSearch:
		tools, err = s.checkSearch(ctx, c)
	case KindPlugin:
		tools, err = s.checkPlugin(ctx, c)
	case KindFlow:
		tools, err = s.checkFlow(ctx, c)
		if err == nil && len(off) > 0 {
			// The one tool keeps its switch even when the flow was renamed.
			off = append(off, tools[0].Name)
		}
	}
	if err != nil {
		return scrubErr(err, c.secrets())
	}
	for i := range tools {
		tools[i].Off = contains(off, tools[i].Name)
	}
	c.Tools = tools
	return nil
}
