package studio

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"mercury/internal/apptag"
	"regexp"
	"time"

	"mercury/internal/identity"
	"mercury/internal/llm"
	"mercury/internal/varspec"
)

// Config is everything that shapes an assistant's answers.
type Config struct {
	// Prompt is the system instruction. {{name}} placeholders become fields
	// the person fills in before the first message.
	Prompt string `json:"prompt"`
	// Variables declare the prompt's {{placeholders}}: a label, a type, whether
	// the field is required, a default, the options of a choice. A placeholder
	// with no declaration is optional text. Only names found in the prompt are kept.
	Variables []varspec.Spec `json:"variables,omitempty"`
	// Greeting is shown before the first message; it is not sent to the model.
	Greeting     string     `json:"greeting"`
	CredentialID string     `json:"credential_id"`
	Model        string     `json:"model"`
	Params       llm.Params `json:"params"`
	// HistoryTokens is how much of the earlier conversation the model sees.
	HistoryTokens int `json:"history_tokens"`
	// The fallback model answers when the main one fails before saying anything:
	// the provider is down, out of money or rate-limited.
	FallbackCredentialID string `json:"fallback_credential_id,omitempty"`
	FallbackModel        string `json:"fallback_model,omitempty"`
	// Knowledge is the libraries the assistant answers from.
	Knowledge Knowledge `json:"knowledge"`
	// Agent is the tools the assistant may use.
	Agent Agent `json:"agent"`
	// Kind is "agent" for an assistant made in the Agents section, "completion"
	// for a text generator, empty for an ordinary assistant. It is set when the agent is created and never changes.
	Kind string `json:"kind,omitempty"`
	// Profile describes an agent or a text generator (role, description, icon);
	// nil for assistants.
	Profile *Profile `json:"profile,omitempty"`
	// Completion holds what only a text generator (Kind "completion") has; nil
	// for every other kind. See completion.go.
	Completion *Completion `json:"completion,omitempty"`
}

// KindAgent is Config.Kind of an agent.
const KindAgent = "agent"

// Profile is how an agent is introduced in lists.
type Profile struct {
	Role        string `json:"role,omitempty"`
	Description string `json:"description,omitempty"`
	// Icon is one emoji or symbol.
	Icon string `json:"icon,omitempty"`
}

func (c Config) hasFallback() bool { return c.FallbackCredentialID != "" && c.FallbackModel != "" }

// Assistant is a configured chat assistant.
type Assistant struct {
	ID        string   `json:"id"`
	OrbitID   string   `json:"orbit_id"`
	Name      string   `json:"name"`
	Config    Config   `json:"config"`
	Variables []string `json:"variables"`
	// VariableSpecs is Variables with their declarations, in the same order.
	VariableSpecs []varspec.Spec `json:"variable_specs"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`

	// Live is the published version people outside the console talk to.
	Live *VersionInfo `json:"live,omitempty"`
	// CreatedBy is the account that made it.
	CreatedBy string `json:"created_by,omitempty"`
	// TagIDs are the ids of the orbit's tags the assistant carries.
	TagIDs []string `json:"tag_ids"`
	// Changed reports draft edits that are not published yet.
	Changed bool       `json:"changed"`
	Public  PublicLink `json:"public"`
}

// VersionInfo summarises a published version.
type VersionInfo struct {
	ID          string    `json:"id"`
	Number      int       `json:"number"`
	PublishedAt time.Time `json:"published_at"`
}

// PublicLink is the assistant's public chat page.
type PublicLink struct {
	Enabled bool   `json:"enabled"`
	Code    string `json:"code,omitempty"`
}

const assistantColumns = `a.id, a.orbit_id, a.name, a.config_json, a.created_at, a.updated_at,
	a.public_code, a.public_enabled, v.id, v.number, v.published_at, v.name, v.config_json, a.created_by
	FROM assistants a LEFT JOIN assistant_versions v ON v.id = a.live_version_id`

const defaultHistoryTokens = 4000

// NewConfig is a config with the defaults filled in. Decode a client's
// config into it, so a field the client leaves out gets its default rather
// than zero (zero history tokens would turn the assistant's memory off).
func NewConfig() Config { return Config{HistoryTokens: defaultHistoryTokens} }

var variableRe = regexp.MustCompile(`\{\{\s*([\pL_][\pL\pN_]{0,39})\s*\}\}`)

// Variables returns the distinct {{placeholders}} in a prompt, in order.
func Variables(prompt string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, m := range variableRe.FindAllStringSubmatch(prompt, 20) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

func render(prompt string, inputs map[string]string) string {
	return variableRe.ReplaceAllStringFunc(prompt, func(m string) string {
		return inputs[variableRe.FindStringSubmatch(m)[1]]
	})
}

// ListAssistants returns the orbit's assistants, most recently changed first.
func (s *Service) ListAssistants(ctx context.Context, orbitID, actor string) ([]Assistant, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+assistantColumns+`
		WHERE a.orbit_id = ? ORDER BY a.updated_at DESC LIMIT 500`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Assistant{}
	for rows.Next() {
		a, err := scanAssistant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()
	tags, err := apptag.IDs(ctx, s.db.R, orbitID, apptag.Assistant)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if t := tags[out[i].ID]; t != nil {
			out[i].TagIDs = t
		}
	}
	return out, nil
}

type scanner interface{ Scan(...any) error }

func scanAssistant(r scanner) (*Assistant, error) {
	a := Assistant{TagIDs: []string{}}
	var cfg string
	var created, updated int64
	var code, vID, vName, vCfg sql.NullString
	var vNumber, vAt sql.NullInt64
	if err := r.Scan(&a.ID, &a.OrbitID, &a.Name, &cfg, &created, &updated, &code, &a.Public.Enabled,
		&vID, &vNumber, &vAt, &vName, &vCfg, &a.CreatedBy); err != nil {
		return nil, err
	}
	a.Public.Code = code.String
	if vID.Valid {
		a.Live = &VersionInfo{ID: vID.String, Number: int(vNumber.Int64), PublishedAt: time.UnixMilli(vAt.Int64)}
	}
	a.Changed = !vID.Valid || vName.String != a.Name || vCfg.String != cfg
	if err := json.Unmarshal([]byte(cfg), &a.Config); err != nil {
		return nil, err
	}
	a.Variables = Variables(a.Config.Prompt)
	a.VariableSpecs = varspec.Merge(a.Variables, a.Config.Variables)
	a.CreatedAt, a.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
	return &a, nil
}

// GetAssistant returns one assistant.
func (s *Service) GetAssistant(ctx context.Context, orbitID, actor, id string) (*Assistant, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	return s.assistant(ctx, orbitID, id)
}

func (s *Service) assistant(ctx context.Context, orbitID, id string) (*Assistant, error) {
	row := s.db.R.QueryRowContext(ctx, `SELECT `+assistantColumns+`
		WHERE a.id = ? AND a.orbit_id = ?`, id, orbitID)
	a, err := scanAssistant(row)
	if err != nil {
		return nil, notFound(err)
	}
	if a.TagIDs, err = apptag.IDsOf(ctx, s.db.R, apptag.Assistant, a.ID); err != nil {
		return nil, err
	}
	return a, nil
}

// CreateAssistant makes a new assistant. It starts on the orbit's default model,
// or else on the first connected provider, so it can answer straight away.
func (s *Service) CreateAssistant(ctx context.Context, orbitID, actor, name string) (*Assistant, error) {
	return s.createAssistant(ctx, orbitID, actor, name, nil)
}

func (s *Service) createAssistant(ctx context.Context, orbitID, actor, name string, shape func(*Config)) (*Assistant, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	name, err := cleanText("name", name, 1, 80)
	if err != nil {
		return nil, err
	}
	cfg := NewConfig()
	st, err := s.settings(ctx, orbitID)
	if err != nil {
		return nil, err
	}
	if st.DefaultCredentialID != "" {
		cfg.CredentialID, cfg.Model = st.DefaultCredentialID, st.DefaultModel
	} else {
		err = s.db.R.QueryRowContext(ctx, `SELECT id FROM provider_credentials WHERE orbit_id = ? ORDER BY created_at LIMIT 1`, orbitID).Scan(&cfg.CredentialID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if shape != nil {
		shape(&cfg)
	}
	now := s.now()
	a := &Assistant{ID: newID(), OrbitID: orbitID, Name: name, Config: cfg, CreatedBy: actor, TagIDs: []string{}, Variables: []string{}, VariableSpecs: []varspec.Spec{}, CreatedAt: now, UpdatedAt: now, Changed: true}
	body, _ := json.Marshal(cfg)
	_, err = s.db.W.ExecContext(ctx, `INSERT INTO assistants(id, orbit_id, name, config_json, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, a.ID, orbitID, a.Name, string(body), actor, now.UnixMilli(), now.UnixMilli())
	if err != nil {
		return nil, err
	}
	return a, nil
}

// UpdateAssistant replaces an assistant's name and configuration.
func (s *Service) UpdateAssistant(ctx context.Context, orbitID, actor, id, name string, cfg Config) (*Assistant, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	name, err := cleanText("name", name, 1, 80)
	if err != nil {
		return nil, err
	}
	// The kind never changes; an older client that does not know about it
	// must not turn an agent back into an assistant.
	var prev string
	if err := s.db.R.QueryRowContext(ctx, `SELECT config_json FROM assistants WHERE id = ? AND orbit_id = ?`, id, orbitID).Scan(&prev); err != nil {
		return nil, notFound(err)
	}
	var old Config
	_ = json.Unmarshal([]byte(prev), &old)
	cfg.Kind = old.Kind
	if cfg.Profile == nil {
		cfg.Profile = old.Profile
	}
	if cfg.Completion == nil {
		cfg.Completion = old.Completion
	}
	if err := s.validateConfig(ctx, orbitID, &cfg); err != nil {
		return nil, err
	}
	body, _ := json.Marshal(cfg)
	now := s.now()
	res, err := s.db.W.ExecContext(ctx, `UPDATE assistants SET name = ?, config_json = ?, updated_at = ? WHERE id = ? AND orbit_id = ?`,
		name, string(body), now.UnixMilli(), id, orbitID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, identity.ErrNotFound
	}
	return s.assistant(ctx, orbitID, id)
}

func (s *Service) validateConfig(ctx context.Context, orbitID string, c *Config) error {
	var err error
	if c.Prompt, err = cleanText("prompt", c.Prompt, 0, 20000); err != nil {
		return err
	}
	if c.Variables, err = varspec.Normalize(c.Variables, Variables(c.Prompt)); err != nil {
		return variableFailure(err)
	}
	if c.Greeting, err = cleanText("greeting", c.Greeting, 0, 2000); err != nil {
		return err
	}
	if c.Model, err = cleanText("model", c.Model, 0, 200); err != nil {
		return err
	}
	if c.CredentialID != "" {
		if _, err := s.credential(ctx, orbitID, c.CredentialID); err != nil {
			return validation("credential_id", "invalid", "unknown provider")
		}
	}
	if c.FallbackModel, err = cleanText("fallback_model", c.FallbackModel, 0, 200); err != nil {
		return err
	}
	if c.FallbackCredentialID != "" {
		if _, err := s.credential(ctx, orbitID, c.FallbackCredentialID); err != nil {
			return validation("fallback_credential_id", "invalid", "unknown provider")
		}
	}
	p := c.Params
	if p.Temperature != nil && (*p.Temperature < 0 || *p.Temperature > 2) {
		return validation("temperature", "invalid", "must be between 0 and 2")
	}
	if p.TopP != nil && (*p.TopP < 0 || *p.TopP > 1) {
		return validation("top_p", "invalid", "must be between 0 and 1")
	}
	if p.MaxTokens < 0 || p.MaxTokens > 200000 {
		return validation("max_tokens", "invalid", "must be between 0 and 200000")
	}
	if c.HistoryTokens < 0 || c.HistoryTokens > 200000 {
		return validation("history_tokens", "invalid", "must be between 0 and 200000")
	}
	if err := s.validateKnowledge(ctx, orbitID, &c.Knowledge); err != nil {
		return err
	}
	if err := s.validateProfile(c); err != nil {
		return err
	}
	if err := validateCompletion(c); err != nil {
		return err
	}
	return s.validateAgent(ctx, orbitID, &c.Agent)
}

// DeleteAssistant removes an assistant with all its conversations.
//
// Deletion rule: nothing may keep pointing at what is deleted here. Tables
// with one kind of parent have ON DELETE CASCADE; columns that name an app
// (an assistant or a flow) are cleared by delete triggers (migrations 0011,
// 0110); files in blob storage are removed by the caller after the commit.
// storetest.Leftovers checks the whole schema for this.
func (s *Service) DeleteAssistant(ctx context.Context, orbitID, actor, id string) error {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return err
	}
	keys := s.agentFileKeys(ctx, id)
	res, err := s.db.W.ExecContext(ctx, `DELETE FROM assistants WHERE id = ? AND orbit_id = ?`, id, orbitID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return identity.ErrNotFound
	}
	for _, k := range keys {
		_ = s.blobs.Delete(ctx, k) // the rows went with the assistant
	}
	return nil
}

// variableFailure turns a bad declaration into a validation error on the config.
func variableFailure(err error) error {
	var ve *varspec.Error
	if errors.As(err, &ve) {
		return validation("variables."+ve.Field, "invalid", ve.Reason)
	}
	return err
}
