package studio

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"mercury/internal/identity"
	"mercury/internal/varspec"
)

// ErrNotPublished means the assistant has no live version yet.
var ErrNotPublished = errors.New("assistant is not published")

// Version is a frozen copy of an assistant's settings.
type Version struct {
	ID          string    `json:"id"`
	Number      int       `json:"number"`
	Name        string    `json:"name"`
	Notes       string    `json:"notes"`
	PublishedBy string    `json:"published_by"`
	PublishedAt time.Time `json:"published_at"`
	Live        bool      `json:"live"`
}

// Publish freezes the current draft as a new version and makes it live.
// Nothing outside the console sees draft edits until the next Publish.
func (s *Service) Publish(ctx context.Context, orbitID, actor, id, notes string) (*Assistant, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	notes, err := cleanText("notes", notes, 0, 500)
	if err != nil {
		return nil, err
	}
	versionID := newID()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		// Hold the draft row from validation through the version insert. An edit
		// or a second publish must wait until this snapshot has been committed.
		if _, err := tx.ExecContext(ctx, `UPDATE assistants SET updated_at = updated_at WHERE id = ? AND orbit_id = ?`, id, orbitID); err != nil {
			return err
		}
		a, err := scanAssistant(tx.QueryRowContext(ctx, `SELECT `+assistantColumns+` WHERE a.id = ? AND a.orbit_id = ?`, id, orbitID))
		if err != nil {
			return notFound(err)
		}
		if a.Config.CredentialID == "" || a.Config.Model == "" {
			return ErrNotConfigured
		}
		if a.Config.Kind == KindCompletion && a.Config.Prompt == "" {
			return validation("prompt", "required", "write the prompt template first")
		}
		if !a.Changed {
			return nil
		}
		var next int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(number), 0) + 1 FROM assistant_versions WHERE assistant_id = ?`, id).Scan(&next); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO assistant_versions(id, assistant_id, number, name, config_json, notes, published_by, published_at)
			SELECT ?, id, ?, name, config_json, ?, ?, ? FROM assistants WHERE id = ?`,
			versionID, next, notes, actor, s.now().UnixMilli(), id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE assistants SET live_version_id = ? WHERE id = ?`, versionID, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.assistant(ctx, orbitID, id)
}

// ListVersions returns published versions, newest first.
func (s *Service) ListVersions(ctx context.Context, orbitID, actor, id string) ([]Version, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if _, err := s.assistant(ctx, orbitID, id); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT v.id, v.number, v.name, v.notes, COALESCE(ac.name, ''), v.published_at, v.id = a.live_version_id
		FROM assistant_versions v JOIN assistants a ON a.id = v.assistant_id
		LEFT JOIN accounts ac ON ac.id = v.published_by
		WHERE v.assistant_id = ? ORDER BY v.number DESC LIMIT 200`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Version{}
	for rows.Next() {
		var v Version
		var at int64
		var live sql.NullBool
		if err := rows.Scan(&v.ID, &v.Number, &v.Name, &v.Notes, &v.PublishedBy, &at, &live); err != nil {
			return nil, err
		}
		v.PublishedAt, v.Live = time.UnixMilli(at), live.Bool
		out = append(out, v)
	}
	return out, rows.Err()
}

// VersionConfig reads the config a published version holds, so a caller can
// look at what a restore would bring back.
func (s *Service) VersionConfig(ctx context.Context, orbitID, actor, id, versionID string) (*Config, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if _, err := s.assistant(ctx, orbitID, id); err != nil {
		return nil, err
	}
	var raw string
	if err := s.db.R.QueryRowContext(ctx, `SELECT config_json FROM assistant_versions WHERE id = ? AND assistant_id = ?`, versionID, id).Scan(&raw); err != nil {
		return nil, notFound(err)
	}
	cfg := NewConfig()
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// RestoreVersion copies a published version back into the draft. The live
// version does not change until the draft is published again.
func (s *Service) RestoreVersion(ctx context.Context, orbitID, actor, id, versionID string) (*Assistant, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	if _, err := s.assistant(ctx, orbitID, id); err != nil {
		return nil, err
	}
	res, err := s.db.W.ExecContext(ctx, `UPDATE assistants SET
		name = (SELECT name FROM assistant_versions WHERE id = ?1 AND assistant_id = ?2),
		config_json = (SELECT config_json FROM assistant_versions WHERE id = ?1 AND assistant_id = ?2),
		updated_at = ?3
		WHERE id = ?2 AND EXISTS (SELECT 1 FROM assistant_versions WHERE id = ?1 AND assistant_id = ?2)`,
		versionID, id, s.now().UnixMilli())
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, identity.ErrNotFound
	}
	return s.assistant(ctx, orbitID, id)
}

// SetPublicLink turns the public chat page on or off. A new link replaces the
// old one, so anyone holding the old address loses access.
func (s *Service) SetPublicLink(ctx context.Context, orbitID, actor, id string, enabled, newCode bool) (*Assistant, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	a, err := s.assistant(ctx, orbitID, id)
	if err != nil {
		return nil, err
	}
	if enabled && a.Live == nil {
		return nil, ErrNotPublished
	}
	code := a.Public.Code
	if code == "" || newCode {
		code = randomToken(12)
	}
	_, err = s.db.W.ExecContext(ctx, `UPDATE assistants SET public_enabled = ?, public_code = ? WHERE id = ?`, enabled, code, id)
	if err != nil {
		return nil, err
	}
	return s.assistant(ctx, orbitID, id)
}

// live loads the published settings of an assistant.
func (s *Service) live(ctx context.Context, where string, arg any) (*runtime, string, string, error) {
	var rt runtime
	var name, cfg string
	err := s.db.R.QueryRowContext(ctx, `SELECT a.orbit_id, a.id, v.name, v.config_json
		FROM assistants a JOIN assistant_versions v ON v.id = a.live_version_id WHERE `+where, arg).
		Scan(&rt.orbitID, &rt.assistantID, &name, &cfg)
	if err != nil {
		return nil, "", "", notFound(err)
	}
	if err := json.Unmarshal([]byte(cfg), &rt.config); err != nil {
		return nil, "", "", err
	}
	rt.specs = varspec.Merge(Variables(rt.config.Prompt), rt.config.Variables)
	return &rt, name, rt.config.Greeting, nil
}

// App is what an end user may know about a published assistant.
type App struct {
	Name      string   `json:"name"`
	Greeting  string   `json:"greeting"`
	Variables []string `json:"variables"`
	// VariableSpecs says which are required, their types, defaults and options.
	VariableSpecs []varspec.Spec `json:"variable_specs"`
	// Mode is "completion" for a text generator (a form and one answer, no
	// chat) and "chat" for everything else.
	Mode string `json:"mode"`
	// MainVariable is the form field a text generator searches knowledge with.
	MainVariable string `json:"main_variable,omitempty"`
}

// Visitor identifies an end user: a public-link visitor or an API caller's user.
type Visitor struct {
	code    string // public link code, or
	keyHash []byte // API key hash
	user    string
}

// PublicVisitor is a browser on the public chat page.
func PublicVisitor(code, visitorID string) Visitor {
	return Visitor{code: code, user: "v:" + visitorID}
}

// APIVisitor is an end user named by a Service API caller.
func APIVisitor(secret, user string) Visitor {
	h := sha256.Sum256([]byte(secret))
	return Visitor{keyHash: h[:], user: "api:" + strings.TrimSpace(user)}
}

// endUser resolves v for calls that touch conversations, which belong to one end user.
func (s *Service) endUser(ctx context.Context, v Visitor) (*runtime, error) {
	if u := strings.TrimPrefix(v.user, "api:"); u == "" || len(u) > 200 {
		return nil, validation("user", "required", "name the end user (1-200 characters)")
	}
	rt, _, _, err := s.resolve(ctx, v)
	return rt, err
}

func (s *Service) resolve(ctx context.Context, v Visitor) (*runtime, string, string, error) {
	if v.code != "" {
		return s.live(ctx, `a.public_code = ? AND a.public_enabled = 1`, v.code)
	}
	var keyID, assistantID string
	var lastUsed sql.NullInt64
	err := s.db.R.QueryRowContext(ctx, `SELECT id, assistant_id, last_used_at FROM api_keys WHERE key_hash = ?`, v.keyHash).
		Scan(&keyID, &assistantID, &lastUsed)
	if err != nil {
		return nil, "", "", ErrBadAPIKey
	}
	if now := s.now().UnixMilli(); !lastUsed.Valid || now-lastUsed.Int64 > 60_000 {
		_, _ = s.db.W.ExecContext(ctx, `UPDATE api_keys SET last_used_at = ? WHERE id = ?`, now, keyID)
	}
	rt, name, greeting, err := s.live(ctx, `a.id = ?`, assistantID)
	if errors.Is(err, identity.ErrNotFound) {
		return nil, "", "", ErrNotPublished
	}
	return rt, name, greeting, err
}

// AppInfo describes the published assistant behind v.
func (s *Service) AppInfo(ctx context.Context, v Visitor) (*App, error) {
	rt, name, greeting, err := s.resolve(ctx, v)
	if err != nil {
		return nil, err
	}
	app := &App{Name: name, Greeting: greeting, Variables: specNames(rt.specs), VariableSpecs: rt.specs, Mode: "chat"}
	if rt.config.Kind == KindCompletion {
		app.Mode, app.MainVariable, app.Greeting = "completion", MainVariable(rt.config, rt.specs), ""
	}
	return app, nil
}

// AppChat runs one end-user turn against the live version.
func (s *Service) AppChat(ctx context.Context, v Visitor, in ChatInput,
	onStart func(conversationID, messageID string) error, onDelta func(string) error) (*ChatResult, error) {
	rt, err := s.endUser(ctx, v)
	if err != nil {
		return nil, err
	}
	source := "web"
	if v.code == "" {
		source = "api"
	}
	return s.run(ctx, *rt, owner{endUser: v.user, source: source}, in, onStart, onDelta)
}

// AppConversations lists the end user's conversations.
func (s *Service) AppConversations(ctx context.Context, v Visitor) ([]Conversation, error) {
	rt, err := s.endUser(ctx, v)
	if err != nil {
		return nil, err
	}
	return s.listConversations(ctx, rt.assistantID, owner{endUser: v.user})
}

// AppMessages returns one of the end user's conversations.
func (s *Service) AppMessages(ctx context.Context, v Visitor, convID string) ([]Message, error) {
	rt, err := s.endUser(ctx, v)
	if err != nil {
		return nil, err
	}
	return s.messages(ctx, rt.assistantID, owner{endUser: v.user}, convID)
}

// AppDeleteConversation removes one of the end user's conversations.
func (s *Service) AppDeleteConversation(ctx context.Context, v Visitor, convID string) error {
	rt, err := s.endUser(ctx, v)
	if err != nil {
		return err
	}
	return s.deleteConversation(ctx, rt.assistantID, owner{endUser: v.user}, convID)
}

// ErrBadAPIKey means the Service API key is unknown or revoked.
var ErrBadAPIKey = errors.New("invalid API key")

// APIKey is a Service API key; the secret itself is shown only once.
type APIKey struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

const apiKeyPrefix = "mk-"

// CreateAPIKey issues a key for calling the assistant from other programs.
func (s *Service) CreateAPIKey(ctx context.Context, orbitID, actor, assistantID, name string) (*APIKey, string, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, "", err
	}
	if _, err := s.assistant(ctx, orbitID, assistantID); err != nil {
		return nil, "", err
	}
	name, err := cleanText("name", name, 1, 60)
	if err != nil {
		return nil, "", err
	}
	secret := apiKeyPrefix + randomToken(32)
	h := sha256.Sum256([]byte(secret))
	k := &APIKey{ID: newID(), Name: name, Prefix: secret[:len(apiKeyPrefix)+6], CreatedAt: s.now()}
	_, err = s.db.W.ExecContext(ctx, `INSERT INTO api_keys(id, orbit_id, assistant_id, name, prefix, key_hash, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, k.ID, orbitID, assistantID, k.Name, k.Prefix, h[:], actor, k.CreatedAt.UnixMilli())
	if err != nil {
		return nil, "", err
	}
	return k, secret, nil
}

// ListAPIKeys returns the assistant's keys without their secrets.
func (s *Service) ListAPIKeys(ctx context.Context, orbitID, actor, assistantID string) ([]APIKey, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	if _, err := s.assistant(ctx, orbitID, assistantID); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, name, prefix, created_at, last_used_at FROM api_keys
		WHERE assistant_id = ? ORDER BY created_at LIMIT 100`, assistantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []APIKey{}
	for rows.Next() {
		var k APIKey
		var created int64
		var used sql.NullInt64
		if err := rows.Scan(&k.ID, &k.Name, &k.Prefix, &created, &used); err != nil {
			return nil, err
		}
		k.CreatedAt = time.UnixMilli(created)
		if used.Valid {
			t := time.UnixMilli(used.Int64)
			k.LastUsedAt = &t
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// DeleteAPIKey revokes a key at once.
func (s *Service) DeleteAPIKey(ctx context.Context, orbitID, actor, assistantID, keyID string) error {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return err
	}
	res, err := s.db.W.ExecContext(ctx, `DELETE FROM api_keys WHERE id = ? AND assistant_id = ? AND orbit_id = ?`, keyID, assistantID, orbitID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return identity.ErrNotFound
	}
	return nil
}

func randomToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func specNames(specs []varspec.Spec) []string {
	out := make([]string, len(specs))
	for i, s := range specs {
		out[i] = s.Name
	}
	return out
}
