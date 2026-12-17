package connector

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base32"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"mercury/internal/identity"
)

// Plugin debugging: a developer runs a plugin build against a real orbit
// without publishing it. An admin makes a debug key (orbit-scoped, stored as a
// hash, shown once, valid for at most 7 days, at most 3 active per orbit);
// `mercuryctl plugin debug` uploads a build with it. The build becomes a
// connector of the kind 'plugin' whose config carries the key's ID. Such a
// debug plugin
//   - passes the same checks as a normal upload (the file scan runs in the HTTP
//     layer before UploadDebug; the module and manifest checks are shared);
//   - shows in the orbit's tool list marked as debug;
//   - runs only for the console: Bind skips it unless the context was marked
//     with WithConsole, which only session-authenticated requests carry, so
//     public pages, the Service API, MCP, webhooks and triggers never see it;
//   - cannot expose endpoints;
//   - is deleted when its key is revoked or expires.
const (
	MaxDebugKeys    = 3
	MaxDebugTTL     = 7 * 24 * time.Hour
	maxDebugSlots   = 5 // plugins one key may hold at once
	maxDebugCalls   = 50
	debugKeyPrefix  = "mdk-"
	maxDebugPayload = 8 << 10
)

var (
	// ErrDebugOff means the orbit's policy does not allow debugging.
	ErrDebugOff = errors.New("plugin debugging is turned off for this orbit")
	// ErrTooManyDebugKeys means the orbit already has the most active keys.
	ErrTooManyDebugKeys = errors.New("an orbit may have at most 3 active debug keys")
	// ErrBadDebugKey is for a key that is unknown, revoked or expired.
	ErrBadDebugKey = errors.New("the debug key is invalid, revoked or expired")
	// ErrTooManyDebugPlugins means a key already holds the most debug plugins.
	ErrTooManyDebugPlugins = errors.New("a debug key may hold at most 5 plugins")
)

type consoleKey struct{}

// WithConsole marks a context as a console request (a signed-in person),
// the only place debug plugins may run.
func WithConsole(ctx context.Context) context.Context {
	return context.WithValue(ctx, consoleKey{}, true)
}

// IsConsole reports whether ctx was marked with WithConsole.
func IsConsole(ctx context.Context) bool { return isConsole(ctx) }

func isConsole(ctx context.Context) bool {
	v, _ := ctx.Value(consoleKey{}).(bool)
	return v
}

// DebugKey is a debug key as admins see it; the secret is never kept.
type DebugKey struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Hint       string    `json:"hint"` // the last characters of the key
	CreatedBy  string    `json:"created_by"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	LastUsedAt time.Time `json:"last_used_at,omitempty"`
}

// DebugKeyInfo says whom a presented key belongs to.
type DebugKeyInfo struct {
	ID      string
	OrbitID string
	Name    string
}

func hashKey(secret string) []byte {
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

// purgeDebug deletes the orbit's debug plugins whose key was revoked or expired.
func (s *Service) purgeDebug(ctx context.Context, orbitID string) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, config_json FROM connectors WHERE orbit_id = ? AND kind = 'plugin' AND config_json LIKE '%"debug_key"%'`, orbitID)
	if err != nil {
		return
	}
	var all []struct {
		id  string
		cfg Config
	}
	for rows.Next() {
		var id, cj string
		var cfg Config
		if rows.Scan(&id, &cj) == nil && json.Unmarshal([]byte(cj), &cfg) == nil && cfg.DebugKey != "" {
			all = append(all, struct {
				id  string
				cfg Config
			}{id, cfg})
		}
	}
	_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
	now := s.now().UnixMilli()
	for _, c := range all {
		if s.debugKeyLiveAt(ctx, c.cfg.DebugKey, now) {
			continue
		}
		if _, err := s.db.W.ExecContext(ctx, `DELETE FROM connectors WHERE id = ? AND orbit_id = ?`, c.id, orbitID); err != nil {
			continue
		}
		_, _ = s.db.W.ExecContext(ctx, `DELETE FROM plugin_debug_calls WHERE connector_id = ?`, c.id)
		s.dropClient(c.id)
		s.gcPlugin(ctx, c.cfg.PluginSHA)
	}
}

// PurgeDebugAll removes the debug plugins of every orbit whose key is gone;
// the maintenance sweep calls it.
func (s *Service) PurgeDebugAll(ctx context.Context) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT DISTINCT orbit_id FROM connectors WHERE kind = 'plugin' AND config_json LIKE '%"debug_key"%'`)
	if err != nil {
		return
	}
	var orbits []string
	for rows.Next() {
		var o string
		if rows.Scan(&o) == nil {
			orbits = append(orbits, o)
		}
	}
	_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
	for _, o := range orbits {
		s.purgeDebug(ctx, o)
	}
}

func (s *Service) debugKeyLiveAt(ctx context.Context, id string, nowMS int64) bool {
	var n int
	err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM plugin_debug_keys WHERE id = ? AND revoked_at = 0 AND expires_at > ?`, id, nowMS).Scan(&n)
	return err == nil && n > 0
}

func (s *Service) debugAdmin(ctx context.Context, orbitID, actor string) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return err
	}
	return nil
}

// CreateDebugKey makes a key and returns its secret, which is shown once.
// ttl is capped at MaxDebugTTL (zero means the maximum).
func (s *Service) CreateDebugKey(ctx context.Context, orbitID, actor, name string, ttl time.Duration) (*DebugKey, string, error) {
	if err := s.debugAdmin(ctx, orbitID, actor); err != nil {
		return nil, "", err
	}
	set, err := s.pluginSettings(ctx, orbitID)
	if err != nil {
		return nil, "", err
	}
	if set.DebugPolicy != DebugAdmins {
		return nil, "", ErrDebugOff
	}
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 80 {
		return nil, "", validation("name", "required", "name is required, at most 80 characters")
	}
	if ttl <= 0 || ttl > MaxDebugTTL {
		ttl = MaxDebugTTL
	}
	if ttl < time.Minute {
		return nil, "", validation("ttl", "too_short", "a debug key lives at least a minute")
	}
	s.purgeDebug(ctx, orbitID)
	now := s.now()
	var active int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM plugin_debug_keys WHERE orbit_id = ? AND revoked_at = 0 AND expires_at > ?`, orbitID, now.UnixMilli()).Scan(&active); err != nil {
		return nil, "", err
	}
	if active >= MaxDebugKeys {
		return nil, "", ErrTooManyDebugKeys
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return nil, "", err
	}
	secret := debugKeyPrefix + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw))
	k := &DebugKey{ID: uuid.Must(uuid.NewV7()).String(), Name: name, Hint: secret[len(secret)-4:], CreatedBy: actor,
		CreatedAt: now, ExpiresAt: now.Add(ttl)}
	// Old dead rows go with the new one.
	_, _ = s.db.W.ExecContext(ctx, `DELETE FROM plugin_debug_keys WHERE orbit_id = ? AND (revoked_at > 0 OR expires_at < ?)`, orbitID, now.Add(-MaxDebugTTL).UnixMilli())
	if _, err := s.db.W.ExecContext(ctx, `INSERT INTO plugin_debug_keys(id, orbit_id, name, key_hash, key_hint, created_by, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		k.ID, orbitID, k.Name, hashKey(secret), k.Hint, actor, now.UnixMilli(), k.ExpiresAt.UnixMilli()); err != nil {
		return nil, "", err
	}
	return k, secret, nil
}

// DebugKeys lists the orbit's active keys.
func (s *Service) DebugKeys(ctx context.Context, orbitID, actor string) ([]DebugKey, error) {
	if err := s.debugAdmin(ctx, orbitID, actor); err != nil {
		return nil, err
	}
	s.purgeDebug(ctx, orbitID)
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, name, key_hint, created_by, created_at, expires_at, last_used_at FROM plugin_debug_keys
		WHERE orbit_id = ? AND revoked_at = 0 AND expires_at > ? ORDER BY created_at`, orbitID, s.now().UnixMilli())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []DebugKey{}
	for rows.Next() {
		var k DebugKey
		var c, e, l int64
		if err := rows.Scan(&k.ID, &k.Name, &k.Hint, &k.CreatedBy, &c, &e, &l); err != nil {
			return nil, err
		}
		k.CreatedAt, k.ExpiresAt = time.UnixMilli(c), time.UnixMilli(e)
		if l > 0 {
			k.LastUsedAt = time.UnixMilli(l)
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// RevokeDebugKey ends a key at once and deletes the plugins uploaded with it.
func (s *Service) RevokeDebugKey(ctx context.Context, orbitID, actor, id string) error {
	if err := s.debugAdmin(ctx, orbitID, actor); err != nil {
		return err
	}
	res, err := s.db.W.ExecContext(ctx, `UPDATE plugin_debug_keys SET revoked_at = ? WHERE id = ? AND orbit_id = ? AND revoked_at = 0`, s.now().UnixMilli(), id, orbitID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return identity.ErrNotFound
	}
	s.purgeDebug(ctx, orbitID)
	return nil
}

// AuthDebugKey finds the key a request presents. It fails with ErrBadDebugKey
// for an unknown, revoked or expired key, and with ErrDebugOff when the orbit
// turned debugging off since.
func (s *Service) AuthDebugKey(ctx context.Context, secret string) (*DebugKeyInfo, error) {
	if !strings.HasPrefix(secret, debugKeyPrefix) || len(secret) > 100 {
		return nil, ErrBadDebugKey
	}
	h := hashKey(secret)
	var info DebugKeyInfo
	var stored []byte
	var revoked, expires int64
	err := s.db.R.QueryRowContext(ctx, `SELECT id, orbit_id, name, key_hash, revoked_at, expires_at FROM plugin_debug_keys WHERE key_hash = ?`, h).
		Scan(&info.ID, &info.OrbitID, &info.Name, &stored, &revoked, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrBadDebugKey
	}
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare(stored, h) != 1 || revoked != 0 || expires <= s.now().UnixMilli() {
		return nil, ErrBadDebugKey
	}
	set, err := s.pluginSettings(ctx, info.OrbitID)
	if err != nil {
		return nil, err
	}
	if set.DebugPolicy != DebugAdmins {
		return nil, ErrDebugOff
	}
	_, _ = s.db.W.ExecContext(ctx, `UPDATE plugin_debug_keys SET last_used_at = ? WHERE id = ?`, s.now().UnixMilli(), info.ID)
	return &info, nil
}

// DebugUpload is the answer to a debug upload.
type DebugUpload struct {
	ConnectorID string         `json:"connector_id"`
	Name        string         `json:"name"`
	SHA256      string         `json:"sha256"`
	Size        int64          `json:"size"`
	Replaced    bool           `json:"replaced"`
	Tools       []string       `json:"tools"`
	ExpiresAt   time.Time      `json:"expires_at"`
	Manifest    PluginManifest `json:"manifest"`
}

// UploadDebug stores a build in the debug slot of the key: the plugin of the
// same name is replaced in place (so apps that use it stay attached), a new
// name takes a new slot. env gives the plugin's settings for the test.
func (s *Service) UploadDebug(ctx context.Context, key *DebugKeyInfo, wasm io.Reader, manifest []byte, env map[string]string) (*DebugUpload, error) {
	// The key may have gone while the file was scanned.
	var expires int64
	if err := s.db.R.QueryRowContext(ctx, `SELECT expires_at FROM plugin_debug_keys WHERE id = ? AND revoked_at = 0 AND expires_at > ?`, key.ID, s.now().UnixMilli()).Scan(&expires); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrBadDebugKey
		}
		return nil, err
	}
	up, err := s.ingestPlugin(ctx, key.OrbitID, "", wasm, manifest)
	if err != nil {
		return nil, err
	}
	m := up.Manifest
	if len(env) > 32 {
		return nil, validation("config", "too_many", "at most 32 settings")
	}
	allowed := map[string]bool{}
	for _, k := range m.Permissions.Config {
		allowed[k.Key] = true
	}
	vals := map[string]string{}
	for k, v := range env {
		if !allowed[k] {
			return nil, validation("config", "invalid_name", "the plugin has no setting "+short(k, 40))
		}
		if len(v) > 8192 || strings.ContainsRune(v, 0) {
			return nil, validation("config", "invalid_value", "a value is too long or contains a NUL character")
		}
		if v != "" {
			vals[k] = v
		}
	}
	c := &Connector{orbitID: key.OrbitID, Kind: KindPlugin, Name: clip(m.Name, 80), Description: clip(m.Description, 500), Plugin: &m}
	norm, _ := json.Marshal(m)
	c.spec = string(norm)
	c.Config = Config{Auth: "none", PluginSHA: up.SHA256, PluginSize: up.Size, DebugKey: key.ID}
	if len(vals) > 0 {
		b, _ := json.Marshal(vals)
		c.secret = string(b)
		for k := range vals {
			c.Config.ConfigKeys = append(c.Config.ConfigKeys, k)
		}
	}
	// The same name under the same key is the same slot.
	var oldID, oldCfg string
	err = s.db.R.QueryRowContext(ctx, `SELECT id, config_json FROM connectors WHERE orbit_id = ? AND kind = 'plugin' AND name = ? AND config_json LIKE ?`,
		key.OrbitID, c.Name, `%"debug_key":"`+key.ID+`"%`).Scan(&oldID, &oldCfg)
	replaced := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if !replaced {
		var n int
		if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM connectors WHERE orbit_id = ? AND kind = 'plugin' AND config_json LIKE ?`,
			key.OrbitID, `%"debug_key":"`+key.ID+`"%`).Scan(&n); err != nil {
			return nil, err
		}
		if n >= maxDebugSlots {
			return nil, ErrTooManyDebugPlugins
		}
		c.ID = uuid.Must(uuid.NewV7()).String()
	} else {
		c.ID = oldID
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tools, err := s.checkPlugin(cctx, c)
	if err != nil {
		return nil, validation("file", "invalid", "the plugin could not be loaded: "+Describe(err))
	}
	c.Tools = tools
	enc, err := s.seal(ctx, c)
	if err != nil {
		return nil, err
	}
	now := s.now()
	cfg, _ := json.Marshal(c.Config)
	tj, _ := json.Marshal(stripOff(c.Tools))
	if replaced {
		if _, err := s.db.W.ExecContext(ctx, `UPDATE connectors SET description = ?, config_json = ?, spec = ?, enc_auth = ?, auth_hint = '',
			tools_json = ?, checked_at = ?, error = '', updated_at = ? WHERE id = ?`, c.Description, string(cfg), c.spec, enc, string(tj), now.UnixMilli(), now.UnixMilli(), c.ID); err != nil {
			return nil, err
		}
		s.dropClient(c.ID)
		var old Config
		if json.Unmarshal([]byte(oldCfg), &old) == nil && old.PluginSHA != "" && old.PluginSHA != c.Config.PluginSHA {
			s.gcPlugin(ctx, old.PluginSHA)
		}
	} else if _, err := s.db.W.ExecContext(ctx, `INSERT INTO connectors(id, orbit_id, kind, name, description, config_json, spec, enc_auth, auth_hint, tools_json, off_json, checked_at, error, created_by, created_at, updated_at)
		VALUES (?, ?, 'plugin', ?, ?, ?, ?, ?, '', ?, '[]', ?, '', ?, ?, ?)`, c.ID, key.OrbitID, c.Name, c.Description, string(cfg), c.spec, enc, string(tj),
		now.UnixMilli(), "debug:"+key.ID, now.UnixMilli(), now.UnixMilli()); err != nil {
		return nil, err
	}
	names := make([]string, len(tools))
	for i, t := range tools {
		names[i] = t.Name
	}
	return &DebugUpload{ConnectorID: c.ID, Name: c.Name, SHA256: up.SHA256, Size: up.Size, Replaced: replaced, Tools: names,
		ExpiresAt: time.UnixMilli(expires), Manifest: m}, nil
}

// DebugPlugin is a debug plugin as the debugging page lists it.
type DebugPlugin struct {
	ConnectorID string    `json:"connector_id"`
	Name        string    `json:"name"`
	KeyID       string    `json:"key_id"`
	KeyName     string    `json:"key_name"`
	SHA256      string    `json:"sha256"`
	Size        int64     `json:"size"`
	Tools       []string  `json:"tools"`
	UpdatedAt   time.Time `json:"updated_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// DebugPlugins lists the orbit's debug plugins.
func (s *Service) DebugPlugins(ctx context.Context, orbitID, actor string) ([]DebugPlugin, error) {
	if err := s.debugAdmin(ctx, orbitID, actor); err != nil {
		return nil, err
	}
	s.purgeDebug(ctx, orbitID)
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+columns+` FROM connectors WHERE orbit_id = ? AND kind = 'plugin' AND config_json LIKE '%"debug_key"%' ORDER BY created_at`, orbitID)
	if err != nil {
		return nil, err
	}
	var list []*Connector
	for rows.Next() {
		c, err := scan(rows)
		if err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return nil, err
		}
		list = append(list, c)
	}
	_ = rows.Close()
	out := []DebugPlugin{}
	for _, c := range list {
		p := DebugPlugin{ConnectorID: c.ID, Name: c.Name, KeyID: c.Config.DebugKey, SHA256: c.Config.PluginSHA, Size: c.Config.PluginSize,
			UpdatedAt: c.UpdatedAt, Tools: []string{}}
		for _, t := range c.Tools {
			p.Tools = append(p.Tools, t.Name)
		}
		var e int64
		if err := s.db.R.QueryRowContext(ctx, `SELECT name, expires_at FROM plugin_debug_keys WHERE id = ?`, c.Config.DebugKey).Scan(&p.KeyName, &e); err != nil {
			continue
		}
		p.ExpiresAt = time.UnixMilli(e)
		out = append(out, p)
	}
	return out, nil
}

// DebugCall is one recorded call of a debug plugin.
type DebugCall struct {
	ID         string    `json:"id"`
	Tool       string    `json:"tool"`
	Input      string    `json:"input"`
	Output     string    `json:"output"`
	Error      string    `json:"error,omitempty"`
	Logs       string    `json:"logs,omitempty"`
	IsError    bool      `json:"is_error"`
	DurationMS int64     `json:"duration_ms"`
	CreatedAt  time.Time `json:"created_at"`
}

// DebugCalls returns the last calls of a debug plugin, newest first, with the
// plugin's own log output (what it wrote to stdout, stderr or the log host
// function during each call).
func (s *Service) DebugCalls(ctx context.Context, orbitID, actor, connectorID string) ([]DebugCall, error) {
	if err := s.debugAdmin(ctx, orbitID, actor); err != nil {
		return nil, err
	}
	c, err := s.load(ctx, orbitID, connectorID)
	if err != nil {
		return nil, err
	}
	if c.Config.DebugKey == "" {
		return nil, identity.ErrNotFound
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, tool, input, output, error, logs, is_error, duration_ms, created_at FROM plugin_debug_calls
		WHERE connector_id = ? ORDER BY created_at DESC, id DESC LIMIT ?`, connectorID, maxDebugCalls)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []DebugCall{}
	for rows.Next() {
		var d DebugCall
		var isErr, ms, at int64
		if err := rows.Scan(&d.ID, &d.Tool, &d.Input, &d.Output, &d.Error, &d.Logs, &isErr, &ms, &at); err != nil {
			return nil, err
		}
		d.IsError, d.DurationMS, d.CreatedAt = isErr != 0, ms, time.UnixMilli(at)
		out = append(out, d)
	}
	return out, rows.Err()
}

func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}

// recordDebugCall keeps one call of a debug plugin (the latest 50 per plugin).
func (s *Service) recordDebugCall(c *Connector, tool string, args json.RawMessage, out Output, err error, took time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d := DebugCall{Tool: tool, Input: clipBytes(hideSecret(string(bytes.TrimSpace(args)), c.secrets()), maxDebugPayload),
		Output: clipBytes(out.Text, maxDebugPayload), Logs: clipBytes(out.Logs, maxDebugPayload), IsError: out.IsError, DurationMS: took.Milliseconds()}
	if err != nil {
		d.Error, d.IsError = clipBytes(Describe(scrubErr(err, c.secrets())), 2000), true
	}
	now := s.now().UnixMilli()
	isErr := 0
	if d.IsError {
		isErr = 1
	}
	if _, e := s.db.W.ExecContext(ctx, `INSERT INTO plugin_debug_calls(id, orbit_id, connector_id, tool, input, output, error, logs, is_error, duration_ms, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, uuid.Must(uuid.NewV7()).String(), c.orbitID, c.ID, tool, d.Input, d.Output, d.Error, d.Logs, isErr, d.DurationMS, now); e != nil {
		s.log.Warn("debug call not recorded", "err", e)
		return
	}
	_, _ = s.db.W.ExecContext(ctx, `DELETE FROM plugin_debug_calls WHERE connector_id = ? AND id NOT IN
		(SELECT id FROM plugin_debug_calls WHERE connector_id = ? ORDER BY created_at DESC, id DESC LIMIT ?)`, c.ID, c.ID, maxDebugCalls)
}
