package connector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// KindPlugin is a connector whose tools are a WebAssembly plugin.
const KindPlugin = "plugin"

// Plugin limits.
const (
	// MaxPluginSize caps an uploaded .wasm file.
	MaxPluginSize = 20 << 20

	defaultPluginPages   = 256 // 16 MiB
	maxPluginPages       = 1024
	defaultPluginTimeout = 10 * time.Second
	maxPluginTimeout     = 60 * time.Second
)

// PluginOptions turn plugins on.
type PluginOptions struct {
	// Dir holds the uploaded modules (content-addressed); empty turns plugins off.
	Dir string
	// Client sends the plugins' HTTP requests; nil means Options.Public, which
	// never reaches private networks. Tests use it to reach a local server.
	Client *http.Client
	// Concurrency bounds plugin calls running at once (default 8).
	Concurrency int
}

// PluginManifest describes a plugin: what it offers and what it asks for.
// Admins see it before enabling the plugin.
type PluginManifest struct {
	Name        string       `json:"name"`
	Version     string       `json:"version,omitempty"`
	Description string       `json:"description,omitempty"`
	Tools       []PluginTool `json:"tools"`
	// Endpoints are HTTP endpoints outside services may call once an admin
	// enables them (see endpoints.go and docs/plugin-endpoints.md).
	Endpoints   []PluginEndpoint  `json:"endpoints,omitempty"`
	Permissions PluginPermissions `json:"permissions"`
}

// PluginTool is one tool the plugin offers.
type PluginTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
	ReadOnly    bool            `json:"read_only,omitempty"`
}

// PluginPermissions are the limits the plugin asks for.
type PluginPermissions struct {
	// Hosts the plugin may send HTTP requests to: names, or "*.example.com".
	Hosts []string `json:"hosts,omitempty"`
	// Config lists the settings the admin fills in; secret ones are hidden in
	// the console and in every result.
	Config []PluginConfigKey `json:"config,omitempty"`
	// MaxMemoryPages caps the module's memory in 64 KiB pages (default 256).
	MaxMemoryPages uint32 `json:"max_memory_pages,omitempty"`
	// TimeoutMS bounds one call (default 10000, at most 60000).
	TimeoutMS int `json:"timeout_ms,omitempty"`
}

// PluginConfigKey is one setting.
type PluginConfigKey struct {
	Key      string `json:"key"`
	Label    string `json:"label,omitempty"`
	Secret   bool   `json:"secret,omitempty"`
	Required bool   `json:"required,omitempty"`
}

// PluginUpload is the answer to an upload: the stored module and its manifest.
type PluginUpload struct {
	SHA256   string         `json:"sha256"`
	Size     int64          `json:"size"`
	Manifest PluginManifest `json:"manifest"`
}

var (
	pluginToolRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	pluginHostRe = regexp.MustCompile(`^(\*\.)?[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
	pluginKeyRe  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
	shaRe        = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func pluginInvalid(msg string) error { return validation("manifest", "invalid", msg) }

// ParsePluginManifest reads and checks a manifest; it fills in defaults.
func ParsePluginManifest(raw []byte) (*PluginManifest, error) {
	var m PluginManifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&m); err != nil {
		return nil, pluginInvalid("the manifest is not valid JSON: " + short(err.Error(), 120))
	}
	m.Name = strings.TrimSpace(m.Name)
	if m.Name == "" || utf8.RuneCountInString(m.Name) > 80 {
		return nil, pluginInvalid("name is required, at most 80 characters")
	}
	if utf8.RuneCountInString(m.Version) > 40 || utf8.RuneCountInString(m.Description) > 500 {
		return nil, pluginInvalid("version is at most 40 characters, description at most 500")
	}
	if len(m.Tools) == 0 || len(m.Tools) > 32 {
		return nil, pluginInvalid("a plugin offers 1 to 32 tools")
	}
	seen := map[string]bool{}
	for i := range m.Tools {
		t := &m.Tools[i]
		if !pluginToolRe.MatchString(t.Name) || seen[t.Name] {
			return nil, pluginInvalid("tool names are unique and use letters, digits, _ and - (up to 64): " + short(t.Name, 40))
		}
		seen[t.Name] = true
		if utf8.RuneCountInString(t.Description) > 1000 {
			return nil, pluginInvalid("a tool description is at most 1000 characters")
		}
		if len(bytes.TrimSpace(t.InputSchema)) == 0 || string(bytes.TrimSpace(t.InputSchema)) == "null" {
			t.InputSchema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		var obj map[string]any
		if json.Unmarshal(t.InputSchema, &obj) != nil || len(t.InputSchema) > 64<<10 {
			return nil, pluginInvalid("input_schema of " + t.Name + " must be a JSON Schema object")
		}
	}
	if err := checkPluginEndpoints(m.Endpoints); err != nil {
		return nil, err
	}
	p := &m.Permissions
	if len(p.Hosts) > 32 {
		return nil, pluginInvalid("at most 32 allowed hosts")
	}
	for i, h := range p.Hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if !pluginHostRe.MatchString(h) || strings.Contains(h, "..") {
			return nil, pluginInvalid("an allowed host is a name such as api.example.com or *.example.com, without scheme, port or path: " + short(h, 60))
		}
		p.Hosts[i] = h
	}
	if len(p.Config) > 32 {
		return nil, pluginInvalid("at most 32 settings")
	}
	keys := map[string]bool{}
	for _, k := range p.Config {
		if !pluginKeyRe.MatchString(k.Key) || keys[k.Key] || utf8.RuneCountInString(k.Label) > 200 {
			return nil, pluginInvalid("setting keys are unique, start with a letter and use letters, digits and _: " + short(k.Key, 40))
		}
		keys[k.Key] = true
	}
	if p.MaxMemoryPages == 0 {
		p.MaxMemoryPages = defaultPluginPages
	}
	if p.MaxMemoryPages > maxPluginPages {
		return nil, pluginInvalid(fmt.Sprintf("max_memory_pages is at most %d (%d MiB)", maxPluginPages, maxPluginPages/16))
	}
	switch {
	case p.TimeoutMS == 0:
		p.TimeoutMS = int(defaultPluginTimeout / time.Millisecond)
	case p.TimeoutMS < 100 || p.TimeoutMS > int(maxPluginTimeout/time.Millisecond):
		return nil, pluginInvalid("timeout_ms is between 100 and 60000")
	}
	return &m, nil
}

func (s *Service) pluginsOn() bool { return s.plug != nil && s.plugDir != "" }

func (s *Service) pluginPath(sha string) string {
	return filepath.Join(s.plugDir, sha[:2], sha+".wasm")
}

// pluginWasm reads a stored module.
func (s *Service) pluginWasm(sha string) ([]byte, error) {
	if !s.pluginsOn() {
		return nil, &Failure{Code: "plugins_off", Detail: "plugins are not available on this server"}
	}
	if !shaRe.MatchString(sha) {
		return nil, validation("plugin_sha", "invalid", "the plugin is identified by the sha256 of its file")
	}
	b, err := os.ReadFile(s.pluginPath(sha))
	if errors.Is(err, os.ErrNotExist) {
		return nil, &Failure{Code: "plugin_missing", Detail: "the plugin file is not on this server; upload it again"}
	}
	return b, err
}

// UploadPlugin stores a module and reads its manifest: the one given, or the
// one the module's describe export writes.
func (s *Service) UploadPlugin(ctx context.Context, orbitID, actor string, wasm io.Reader, manifest []byte) (*PluginUpload, error) {
	if err := s.requirePluginManage(ctx, orbitID, actor); err != nil {
		return nil, err
	}
	return s.ingestPlugin(ctx, orbitID, actor, wasm, manifest)
}

// ingestPlugin validates and stores a module (the caller checked who may).
func (s *Service) ingestPlugin(ctx context.Context, orbitID, actor string, wasm io.Reader, manifest []byte) (*PluginUpload, error) {
	if !s.pluginsOn() {
		return nil, &Failure{Code: "plugins_off", Detail: "plugins are not available on this server"}
	}
	data, err := io.ReadAll(io.LimitReader(wasm, MaxPluginSize+1))
	if err != nil {
		return nil, err
	}
	switch {
	case len(data) > MaxPluginSize:
		return nil, validation("file", "too_large", "the plugin is larger than 20 MB")
	case len(data) < 8 || string(data[:4]) != "\x00asm":
		return nil, validation("file", "invalid", "this is not a WebAssembly module (.wasm)")
	}
	var m *PluginManifest
	if len(bytes.TrimSpace(manifest)) > 0 {
		if m, err = ParsePluginManifest(manifest); err != nil {
			return nil, err
		}
	}
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	var info pluginResult
	if m == nil {
		// Ask the module: describe runs with the default limits and no permissions.
		res, err := s.plug.run(ctx, &pluginRun{wasm: data, sha: sha, export: "describe", input: []byte("{}"),
			pages: defaultPluginPages, timeout: defaultPluginTimeout, client: s.plugClient})
		if err != nil {
			var f *Failure
			if errors.As(err, &f) && f.Code == "plugin_no_export" {
				return nil, validation("manifest", "required", "the plugin has no describe function: send its manifest too")
			}
			return nil, validation("file", "invalid", "the plugin could not be loaded: "+Describe(err))
		}
		if res.toolErr != "" {
			return nil, validation("manifest", "describe_failed", "the plugin's describe function failed: "+short(res.toolErr, 200))
		}
		info = res
		if m, err = ParsePluginManifest(res.output); err != nil {
			return nil, err
		}
	} else if info, err = s.plug.check(ctx, data); err != nil {
		return nil, validation("file", "invalid", "the plugin could not be loaded: "+Describe(err))
	}
	if err := extismToolsExist(info, m); err != nil {
		return nil, err
	}
	dst := s.pluginPath(sha)
	if _, err := os.Stat(dst); err != nil {
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return nil, err
		}
		tmp, err := os.CreateTemp(filepath.Dir(dst), "upload-*")
		if err != nil {
			return nil, err
		}
		_, werr := tmp.Write(data)
		if cerr := tmp.Close(); werr == nil {
			werr = cerr
		}
		if werr == nil {
			werr = os.Rename(tmp.Name(), dst)
		}
		if werr != nil {
			_ = os.Remove(tmp.Name())
			return nil, werr
		}
	}
	mj, _ := json.Marshal(m)
	if _, err := s.db.W.ExecContext(ctx, `INSERT INTO plugin_uploads(orbit_id, sha256, size, manifest, uploaded_by, created_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(orbit_id, sha256) DO UPDATE SET manifest = excluded.manifest, uploaded_by = excluded.uploaded_by, created_at = excluded.created_at`,
		orbitID, sha, len(data), string(mj), actor, s.now().UnixMilli()); err != nil {
		return nil, err
	}
	return &PluginUpload{SHA256: sha, Size: int64(len(data)), Manifest: *m}, nil
}

// SweepPlugins deletes plugin files that no connector uses and that nobody
// uploaded in the last 24 hours, and the upload records that went stale.
// It returns how many files it removed.
func (s *Service) SweepPlugins(ctx context.Context) (int, error) {
	if !s.pluginsOn() {
		return 0, nil
	}
	s.PurgeDebugAll(ctx)
	cutoff := s.now().Add(-24 * time.Hour).UnixMilli()
	// An upload record is stale when it is old and its orbit has no connector with the module.
	if _, err := s.db.W.ExecContext(ctx, `DELETE FROM plugin_uploads WHERE created_at < ? AND NOT EXISTS (
		SELECT 1 FROM connectors c WHERE c.orbit_id = plugin_uploads.orbit_id AND c.kind = 'plugin'
		AND c.config_json LIKE '%"' || plugin_uploads.sha256 || '"%')`, cutoff); err != nil {
		return 0, err
	}
	removed := 0
	shards, _ := os.ReadDir(s.plugDir)
	for _, sh := range shards {
		files, _ := os.ReadDir(filepath.Join(s.plugDir, sh.Name()))
		for _, f := range files {
			sha := strings.TrimSuffix(f.Name(), ".wasm")
			if !shaRe.MatchString(sha) || !strings.HasSuffix(f.Name(), ".wasm") {
				continue
			}
			if fi, err := f.Info(); err != nil || fi.ModTime().UnixMilli() >= cutoff {
				continue
			}
			var n int
			if err := s.db.R.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM connectors WHERE kind = 'plugin' AND config_json LIKE ?)
				+ (SELECT COUNT(*) FROM plugin_uploads WHERE sha256 = ?)`, `%"`+sha+`"%`, sha).Scan(&n); err != nil {
				return removed, err
			}
			if n == 0 && os.Remove(s.pluginPath(sha)) == nil {
				removed++
			}
		}
	}
	return removed, nil
}

// OrbitPluginFiles lists the modules an orbit uploaded or connected, for
// ReleasePlugins to remove once the orbit is deleted. Modules are stored by
// hash and shared, so a file another orbit still uses stays.
func (s *Service) OrbitPluginFiles(ctx context.Context, orbitID string) ([]string, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT sha256 FROM plugin_uploads WHERE orbit_id = ?`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			return nil, err
		}
		out = append(out, sha)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	crows, err := s.db.R.QueryContext(ctx, `SELECT config_json FROM connectors WHERE orbit_id = ? AND kind = 'plugin'`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = crows.Close() }()
	for crows.Next() {
		var raw string
		if err := crows.Scan(&raw); err != nil {
			return nil, err
		}
		var c struct {
			PluginSHA string `json:"plugin_sha"`
		}
		if json.Unmarshal([]byte(raw), &c) == nil && c.PluginSHA != "" {
			out = append(out, c.PluginSHA)
		}
	}
	return out, crows.Err()
}

// ReleasePlugins removes each module no connector or upload record uses any
// more (call it after the rows that named them are gone).
func (s *Service) ReleasePlugins(ctx context.Context, shas []string) {
	seen := map[string]bool{}
	for _, sha := range shas {
		if !seen[sha] {
			seen[sha] = true
			s.gcPlugin(ctx, sha)
		}
	}
}

// uploadedBy tells whether the orbit uploaded the module.
func (s *Service) uploadedBy(orbitID, sha string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var n int
	err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM plugin_uploads WHERE orbit_id = ? AND sha256 = ?`, orbitID, sha).Scan(&n)
	return err == nil && n > 0
}

// check compiles a module so a broken file is refused at upload; the result
// tells whether it is an Extism plugin and which functions it exports.
func (rt *pluginRT) check(ctx context.Context, wasm []byte) (pluginResult, error) {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return rt.run(cctx, &pluginRun{wasm: wasm, export: "", input: nil, pages: defaultPluginPages, timeout: 30 * time.Second, compileOnly: true})
}

// extismToolsExist makes sure that every tool of an Extism plugin's manifest
// names an exported function; other plugins need nothing.
func extismToolsExist(info pluginResult, m *PluginManifest) error {
	if !info.extism {
		if len(m.Endpoints) > 0 {
			return validation("manifest", "endpoints_need_extism", "endpoints are only for plugins built with the Extism PDK")
		}
		return nil
	}
	for _, e := range m.Endpoints {
		if !contains(info.exports, EndpointFunc(e.Name)) {
			return validation("manifest", "unknown_function", "the endpoint "+short(e.Name, 40)+" needs an exported function "+EndpointFunc(e.Name))
		}
	}
	for _, t := range m.Tools {
		if !contains(info.exports, t.Name) {
			return validation("manifest", "unknown_function", "the tool "+short(t.Name, 40)+" is not a function the plugin exports (a function takes no arguments and returns an i32)")
		}
	}
	return nil
}

// gcPlugin removes a stored module no connector uses any more.
func (s *Service) gcPlugin(ctx context.Context, sha string) {
	if !s.pluginsOn() || !shaRe.MatchString(sha) {
		return
	}
	var n int
	// An upload record keeps the file too: the orbit may connect it again
	// (the maintenance sweep clears day-old records, then the file).
	if err := s.db.R.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM connectors WHERE kind = 'plugin' AND config_json LIKE ?)
		+ (SELECT COUNT(*) FROM plugin_uploads WHERE sha256 = ?)`, `%"`+sha+`"%`, sha).Scan(&n); err == nil && n == 0 {
		_ = os.Remove(s.pluginPath(sha))
	}
}

// pluginManifest reads the manifest stored with a connector.
func pluginManifest(c *Connector) (*PluginManifest, error) {
	if c.spec == "" {
		return nil, &Failure{Code: "plugin_manifest", Detail: "the plugin has no manifest"}
	}
	return ParsePluginManifest([]byte(c.spec))
}

// pluginValues reads the sealed settings of a plugin connector.
func pluginValues(c *Connector) map[string]string {
	vals := map[string]string{}
	if c.secret != "" {
		_ = json.Unmarshal([]byte(c.secret), &vals)
	}
	return vals
}

// pluginSecrets lists the secret setting values, for hiding them in text.
func pluginSecrets(c *Connector) string {
	m, err := pluginManifest(c)
	if err != nil {
		return stdioSecrets(c.secret) // unknown which are secret: hide them all
	}
	vals := pluginValues(c)
	var out []string
	for _, k := range m.Permissions.Config {
		if k.Secret && vals[k.Key] != "" {
			out = append(out, vals[k.Key])
		}
	}
	return strings.Join(out, "\x00")
}

// applyPlugin validates a plugin connector's module, manifest and settings.
func (s *Service) applyPlugin(c *Connector, cfg *Config, in Input, prevSecret string, creating bool) error {
	if !s.pluginsOn() {
		return validation("kind", "plugins_off", "plugins are not available on this server")
	}
	sha := strings.TrimSpace(cfg.PluginSHA)
	if sha == "" && !creating {
		sha = c.Config.PluginSHA
	}
	if sha == "" {
		return validation("plugin_sha", "required", "upload the plugin first")
	}
	if !s.uploadedBy(c.orbitID, sha) {
		return validation("plugin_sha", "not_uploaded", "this plugin was not uploaded to this orbit: upload the file first")
	}
	wasm, err := s.pluginWasm(sha)
	if err != nil {
		return err
	}
	cfg.PluginSHA, cfg.PluginSize = sha, int64(len(wasm))
	cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer ccancel()
	info, err := s.plug.check(cctx, wasm)
	if err != nil {
		return validation("plugin_sha", "invalid", "the plugin could not be loaded: "+Describe(err))
	}
	// The manifest comes with the request (as the upload returned it) or stays.
	if spec := strings.TrimSpace(in.Spec); spec != "" {
		m, err := ParsePluginManifest([]byte(spec))
		if err != nil {
			return err
		}
		norm, _ := json.Marshal(m)
		c.spec = string(norm)
	} else if c.spec == "" || sha != c.Config.PluginSHA {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		res, err := s.plug.run(ctx, &pluginRun{wasm: wasm, sha: sha, export: "describe", input: []byte("{}"),
			pages: defaultPluginPages, timeout: defaultPluginTimeout, client: s.plugClient})
		if err == nil && res.toolErr != "" {
			err = errors.New(res.toolErr)
		}
		if err != nil {
			return validation("manifest", "required", "send the plugin's manifest: "+Describe(err))
		}
		m, err := ParsePluginManifest(res.output)
		if err != nil {
			return err
		}
		norm, _ := json.Marshal(m)
		c.spec = string(norm)
	}
	m, err := pluginManifest(c)
	if err != nil {
		return err
	}
	if err := extismToolsExist(info, m); err != nil {
		return err
	}
	c.Plugin = m
	// Settings: given keys replace stored ones, an empty value removes one.
	vals := map[string]string{}
	if prevSecret != "" {
		_ = json.Unmarshal([]byte(prevSecret), &vals)
	}
	allowed := map[string]bool{}
	for _, k := range m.Permissions.Config {
		allowed[k.Key] = true
	}
	for k := range vals {
		if !allowed[k] {
			delete(vals, k) // the new version no longer asks for it
		}
	}
	for k, v := range in.Env {
		if !allowed[k] {
			return validation("env", "invalid_name", "the plugin has no setting "+short(k, 40))
		}
		if len(v) > 8192 || strings.ContainsRune(v, 0) {
			return validation("env", "invalid_value", "a value is too long or contains a NUL character")
		}
		if v == "" {
			delete(vals, k)
		} else {
			vals[k] = v
		}
	}
	for _, k := range m.Permissions.Config {
		if k.Required && vals[k.Key] == "" {
			return validation("env", "required", "enter the setting "+k.Key)
		}
	}
	c.secret = ""
	if len(vals) > 0 {
		b, _ := json.Marshal(vals)
		c.secret = string(b)
	}
	cfg.ConfigKeys = make([]string, 0, len(vals))
	for k := range vals {
		cfg.ConfigKeys = append(cfg.ConfigKeys, k)
	}
	sort.Strings(cfg.ConfigKeys)
	return nil
}

// checkPlugin lists the tools the manifest declares, after making sure the
// module is there and loads.
func (s *Service) checkPlugin(ctx context.Context, c *Connector) ([]Tool, error) {
	wasm, err := s.pluginWasm(c.Config.PluginSHA)
	if err != nil {
		return nil, err
	}
	m, err := pluginManifest(c)
	if err != nil {
		return nil, err
	}
	info, err := s.plug.check(ctx, wasm)
	if err != nil {
		return nil, &Failure{Code: "plugin_invalid", Detail: Describe(err)}
	}
	if err := extismToolsExist(info, m); err != nil {
		return nil, &Failure{Code: "plugin_invalid", Detail: Describe(err)}
	}
	tools := make([]Tool, len(m.Tools))
	for i, t := range m.Tools {
		tools[i] = Tool{Name: t.Name, Description: t.Description, Schema: t.InputSchema, ReadOnly: t.ReadOnly}
	}
	return tools, nil
}

// callPlugin runs one tool: the module's call export gets
// {"tool", "arguments", "config"} and writes {"content", "is_error"}.
func (s *Service) callPlugin(ctx context.Context, c *Connector, tool string, args json.RawMessage) (Output, error) {
	wasm, err := s.pluginWasm(c.Config.PluginSHA)
	if err != nil {
		return Output{}, err
	}
	m, err := pluginManifest(c)
	if err != nil {
		return Output{}, err
	}
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage("{}")
	}
	vals := pluginValues(c)
	input, err := json.Marshal(map[string]any{"tool": tool, "arguments": args, "config": vals})
	if err != nil {
		return Output{}, &Failure{Code: "bad_arguments", Detail: "arguments must be valid JSON"}
	}
	res, err := s.plug.run(ctx, &pluginRun{
		wasm: wasm, sha: c.Config.PluginSHA, export: "call", input: input,
		tool: tool, toolInput: args, config: vals,
		pages:   m.Permissions.MaxMemoryPages,
		timeout: time.Duration(m.Permissions.TimeoutMS) * time.Millisecond,
		hosts:   m.Permissions.Hosts, client: s.plugClient,
	})
	if err != nil {
		return Output{Logs: res.logs}, err
	}
	if res.extism {
		// The function's output is the tool's text (JSON or not).
		out := Output{Text: string(res.output), Logs: res.logs}
		if res.toolErr != "" {
			out = Output{Text: res.toolErr, IsError: true, Logs: res.logs}
			if out.Logs != "" {
				out.Text += "\n[plugin log]\n" + out.Logs
			}
		}
		return out, nil
	}
	var reply struct {
		Content json.RawMessage `json:"content"`
		IsError bool            `json:"is_error"`
	}
	if len(bytes.TrimSpace(res.output)) == 0 || json.Unmarshal(res.output, &reply) != nil {
		return Output{Logs: res.logs}, &Failure{Code: "plugin_output", Detail: "the plugin did not return JSON like {\"content\": …, \"is_error\": …}"}
	}
	text := string(reply.Content)
	var str string
	if json.Unmarshal(reply.Content, &str) == nil {
		text = str
	} else if text == "null" {
		text = ""
	}
	out := Output{Text: text, IsError: reply.IsError, Logs: res.logs}
	if out.IsError && out.Logs != "" {
		out.Text += "\n[plugin log]\n" + out.Logs
	}
	return out, nil
}

// PluginsEnabled reports whether this server runs plugins (a plugin directory is set).
func (s *Service) PluginsEnabled() bool { return s.pluginsOn() }
