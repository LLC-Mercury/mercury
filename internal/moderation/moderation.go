// Package moderation checks what goes into and comes out of an app (an
// assistant, an agent, a text generator, a chat flow or a flow) against the
// app's own rules, and answers with a preset reply when something is flagged.
//
// Three checkers exist:
//
//	keywords  up to 100 words or phrases, matched case-insensitively as whole words
//	model     an OpenAI-compatible /moderations call through one of the orbit's providers
//	api       Mercury's own protocol over HTTP:
//	          POST {url} {"point":"input"|"output","text":"...","app_id":"..."}
//	          -> {"flagged":bool,"reason":"..."}  (bearer key, stored encrypted)
//
// The settings belong to the app, not to a published version: a change
// applies at once. Runtimes call Check before the model runs (input) and on
// the final answer (output); both fail open unless the app asks to fail
// closed. A runtime that streams buffers the answer while output checking is
// on, checks it once at the end, and releases either the answer or the preset
// reply (see Settings.Output).
package moderation

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"mercury/internal/identity"
	"mercury/internal/secrets"
	"mercury/internal/store"
)

// Providers.
const (
	ProviderKeywords = "keywords"
	ProviderModel    = "model"
	ProviderAPI      = "api"
)

// Points of a turn where text is checked.
const (
	PointInput  = "input"
	PointOutput = "output"
)

// Limits.
const (
	MaxKeywords   = 100
	MaxKeywordLen = 100
	MaxPresetLen  = 500
	MaxURLLen     = 500
	MaxKeyLen     = 2048
	// maxCheckedRunes is the longest text sent to a model or an API; the
	// rest is not checked. Keywords look at the whole text.
	maxCheckedRunes = 32000
	checkTimeout    = 10 * time.Second
)

// DefaultPreset is the reply when an app set none.
const DefaultPreset = "Sorry, I can't help with that."

// Roles answers "what is this account's role in this orbit".
type Roles interface {
	Role(ctx context.Context, orbitID, accountID string) (string, error)
}

var rank = map[string]int{identity.RoleViewer: 1, identity.RoleEditor: 2, identity.RoleAdmin: 3, identity.RoleOwner: 4}

// Models runs the "model" provider: a /moderations call through the orbit's
// provider credential. The studio service implements it.
type Models interface {
	Moderate(ctx context.Context, orbitID, credentialID, model, text string) (flagged bool, reason string, err error)
}

// Guard is what a runtime needs. The Service implements it.
type Guard interface {
	// Active says which sides of the app are checked.
	Active(ctx context.Context, orbitID, appID string) (input, output bool)
	// Check checks text at a point. A zero Verdict means "nothing to do".
	Check(ctx context.Context, orbitID, appID, point, text string) Verdict
}

// Verdict is the result of one check.
type Verdict struct {
	Flagged bool
	// Reply is what the end user sees instead, set when Flagged.
	Reply string
	// Reason is the checker's reason (a keyword, categories, the API's text).
	Reason string
	// Err is set when the checker itself failed. Flagged tells what the app
	// decided to do about it: false when failing open, true when closed.
	Err string
}

// Note is what a log row records about a verdict: the reason, or the error.
func (v Verdict) Note() string {
	switch {
	case v.Err != "":
		return "checker failed: " + v.Err
	case v.Reason != "":
		return v.Reason
	}
	return ""
}

// Settings are an app's moderation settings.
type Settings struct {
	AppID string `json:"app_id"`
	// Input and Output switch checking of the question and of the answer.
	Input  bool `json:"input"`
	Output bool `json:"output"`
	// Provider is keywords, model or api.
	Provider string   `json:"provider"`
	Keywords []string `json:"keywords"`
	// CredentialID and Model pick the orbit's provider for "model".
	CredentialID string `json:"credential_id"`
	Model        string `json:"model"`
	// URL and APIKey are the "api" provider's endpoint and bearer key. APIKey
	// is write-only: a read never carries it, HasKey tells that one is stored.
	// An empty APIKey on a write keeps the stored key; ClearKey removes it.
	URL      string `json:"url"`
	APIKey   string `json:"api_key,omitempty"`
	HasKey   bool   `json:"has_key"`
	ClearKey bool   `json:"clear_key,omitempty"`
	// Preset is the reply shown when something is flagged.
	Preset string `json:"preset"`
	// FailClosed treats a failing checker as a flag; by default it is ignored.
	FailClosed bool      `json:"fail_closed"`
	UpdatedAt  time.Time `json:"updated_at,omitempty"`
}

func (s Settings) preset() string {
	if p := strings.TrimSpace(s.Preset); p != "" {
		return p
	}
	return DefaultPreset
}

// Service stores settings and runs checks.
type Service struct {
	db     *store.DB
	keys   *secrets.Keyring
	roles  Roles
	client *http.Client
	models Models
	log    *slog.Logger
	now    func() time.Time
}

// Options tune the service.
type Options struct {
	// Client must be the egress client: the "api" provider follows its rules.
	Client *http.Client
	Models Models
	Log    *slog.Logger
	Now    func() time.Time
}

// New creates the service.
func New(db *store.DB, keys *secrets.Keyring, roles Roles, o Options) *Service {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Client == nil {
		o.Client = http.DefaultClient
	}
	return &Service{db: db, keys: keys, roles: roles, client: o.Client, models: o.Models, log: o.Log, now: o.Now}
}

// SetModels connects the "model" provider.
func (s *Service) SetModels(m Models) { s.models = m }

func validation(field, reason, msg string) error {
	return &identity.ValidationError{Field: field, Reason: reason, Message: msg}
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

// appExists reports whether appID is an assistant or a flow of the orbit.
func (s *Service) appExists(ctx context.Context, orbitID, appID string) error {
	var one int
	err := s.db.R.QueryRowContext(ctx, `SELECT 1 FROM assistants WHERE id = ? AND orbit_id = ?
		UNION ALL SELECT 1 FROM flows WHERE id = ? AND orbit_id = ?`, appID, orbitID, appID, orbitID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return identity.ErrNotFound
	}
	return err
}

func (s *Service) wrappedDEK(ctx context.Context, orbitID string) ([]byte, error) {
	var dek []byte
	if err := s.db.R.QueryRowContext(ctx, `SELECT wrapped_dek FROM secrets_keys WHERE orbit_id = ?`, orbitID).Scan(&dek); err != nil {
		return nil, fmt.Errorf("orbit data key: %w", err)
	}
	return dek, nil
}

func keyAD(appID string) []byte { return []byte("app_moderation:" + appID) }

type row struct {
	Settings
	orbitID string
	keyEnc  []byte
}

func defaults(appID string) *row {
	return &row{Settings: Settings{AppID: appID, Provider: ProviderKeywords, Keywords: []string{}}}
}

func (s *Service) load(ctx context.Context, orbitID, appID string) (*row, bool, error) {
	r := defaults(appID)
	var in, out, closed int
	var kw string
	var at int64
	err := s.db.R.QueryRowContext(ctx, `SELECT input_enabled, output_enabled, provider, keywords_json, credential_id, model, api_url,
		api_key_enc, preset, fail_closed, updated_at FROM app_moderation WHERE app_id = ? AND orbit_id = ?`, appID, orbitID).
		Scan(&in, &out, &r.Provider, &kw, &r.CredentialID, &r.Model, &r.URL, &r.keyEnc, &r.Preset, &closed, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	r.orbitID = orbitID
	r.Input, r.Output, r.FailClosed = in != 0, out != 0, closed != 0
	r.UpdatedAt = time.UnixMilli(at)
	if err := json.Unmarshal([]byte(kw), &r.Keywords); err != nil || r.Keywords == nil {
		r.Keywords = []string{}
	}
	r.HasKey = len(r.keyEnc) > 0
	return r, true, nil
}

// Get returns an app's settings; an app that never set any gets the defaults
// (everything off). The API key is never returned.
func (s *Service) Get(ctx context.Context, orbitID, actor, appID string) (*Settings, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if err := s.appExists(ctx, orbitID, appID); err != nil {
		return nil, err
	}
	r, _, err := s.load(ctx, orbitID, appID)
	if err != nil {
		return nil, err
	}
	out := r.Settings
	out.APIKey = ""
	return &out, nil
}

// cleanKeywords trims, drops empty entries and duplicates (ignoring case) and
// checks the limits.
func cleanKeywords(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, k := range in {
		k = strings.Join(strings.Fields(k), " ")
		if k == "" {
			continue
		}
		if utf8.RuneCountInString(k) > MaxKeywordLen {
			return nil, validation("keywords", "too_long", fmt.Sprintf("a keyword is at most %d characters", MaxKeywordLen))
		}
		low := strings.ToLower(k)
		if seen[low] {
			continue
		}
		seen[low] = true
		out = append(out, k)
	}
	if len(out) > MaxKeywords {
		return nil, validation("keywords", "too_many", fmt.Sprintf("at most %d words or phrases", MaxKeywords))
	}
	return out, nil
}

// cleanURL accepts an http(s) address without credentials.
func cleanURL(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", nil
	}
	if len(v) > MaxURLLen {
		return "", validation("url", "too_long", "the address is too long")
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return "", validation("url", "invalid", "the address must be http:// or https:// and carry no login")
	}
	return v, nil
}

// Set replaces an app's settings.
func (s *Service) Set(ctx context.Context, orbitID, actor, appID string, in Settings) (*Settings, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	if err := s.appExists(ctx, orbitID, appID); err != nil {
		return nil, err
	}
	switch in.Provider {
	case ProviderKeywords, ProviderModel, ProviderAPI:
	default:
		return nil, validation("provider", "invalid", "provider is keywords, model or api")
	}
	kw, err := cleanKeywords(in.Keywords)
	if err != nil {
		return nil, err
	}
	preset := strings.TrimSpace(in.Preset)
	if utf8.RuneCountInString(preset) > MaxPresetLen {
		return nil, validation("preset", "too_long", fmt.Sprintf("the reply is at most %d characters", MaxPresetLen))
	}
	cur, _, err := s.load(ctx, orbitID, appID)
	if err != nil {
		return nil, err
	}
	enabled := in.Input || in.Output
	next := &row{Settings: Settings{AppID: appID, Input: in.Input, Output: in.Output, Provider: in.Provider, Keywords: kw,
		Preset: preset, FailClosed: in.FailClosed}, orbitID: orbitID}
	switch in.Provider {
	case ProviderKeywords:
		if enabled && len(kw) == 0 {
			return nil, validation("keywords", "required", "add at least one word or phrase")
		}
	case ProviderModel:
		next.CredentialID, next.Model = strings.TrimSpace(in.CredentialID), strings.TrimSpace(in.Model)
		if utf8.RuneCountInString(next.Model) > 120 {
			return nil, validation("model", "too_long", "the model name is too long")
		}
		if next.CredentialID == "" && enabled {
			return nil, validation("credential_id", "required", "pick a provider")
		}
		if next.CredentialID != "" {
			var one int
			err := s.db.R.QueryRowContext(ctx, `SELECT 1 FROM provider_credentials WHERE id = ? AND orbit_id = ?`, next.CredentialID, orbitID).Scan(&one)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, validation("credential_id", "not_found", "no such provider in this orbit")
			}
			if err != nil {
				return nil, err
			}
		}
	case ProviderAPI:
		if next.URL, err = cleanURL(in.URL); err != nil {
			return nil, err
		}
		if next.URL == "" && enabled {
			return nil, validation("url", "required", "the address is required")
		}
		switch {
		case in.ClearKey:
		case strings.TrimSpace(in.APIKey) != "":
			key := strings.TrimSpace(in.APIKey)
			if len(key) > MaxKeyLen {
				return nil, validation("api_key", "too_long", "the key is too long")
			}
			dek, err := s.wrappedDEK(ctx, orbitID)
			if err != nil {
				return nil, err
			}
			if next.keyEnc, err = s.keys.Encrypt(dek, []byte(key), keyAD(appID)); err != nil {
				return nil, err
			}
		default:
			next.keyEnc = cur.keyEnc // keep the stored key
		}
	}
	// Settings of a provider that is not chosen are kept so that switching
	// back does not lose them; only the chosen provider's values are checked.
	if in.Provider != ProviderModel {
		next.CredentialID, next.Model = cur.CredentialID, cur.Model
	}
	if in.Provider != ProviderAPI {
		next.URL, next.keyEnc = cur.URL, cur.keyEnc
	}
	if in.Provider != ProviderKeywords && len(kw) == 0 {
		next.Keywords = cur.Keywords
	}
	kwJSON, _ := json.Marshal(next.Keywords)
	b2i := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	var key any
	if len(next.keyEnc) > 0 {
		key = next.keyEnc
	}
	_, err = s.db.W.ExecContext(ctx, `INSERT INTO app_moderation(app_id, orbit_id, input_enabled, output_enabled, provider, keywords_json,
		credential_id, model, api_url, api_key_enc, preset, fail_closed, updated_by, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(app_id) DO UPDATE SET input_enabled = excluded.input_enabled, output_enabled = excluded.output_enabled,
			provider = excluded.provider, keywords_json = excluded.keywords_json, credential_id = excluded.credential_id,
			model = excluded.model, api_url = excluded.api_url, api_key_enc = excluded.api_key_enc, preset = excluded.preset,
			fail_closed = excluded.fail_closed, updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
		appID, orbitID, b2i(next.Input), b2i(next.Output), next.Provider, string(kwJSON), next.CredentialID, next.Model, next.URL, key,
		next.Preset, b2i(next.FailClosed), actor, s.now().UnixMilli())
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, orbitID, actor, appID)
}

// Active implements Guard.
func (s *Service) Active(ctx context.Context, orbitID, appID string) (bool, bool) {
	r, found, err := s.load(ctx, orbitID, appID)
	if err != nil || !found {
		if err != nil {
			s.log.Warn("moderation: reading settings", "app", appID, "err", err)
		}
		return false, false
	}
	return r.Input, r.Output
}

// Check implements Guard: it checks text if the app checks that point.
func (s *Service) Check(ctx context.Context, orbitID, appID, point, text string) Verdict {
	r, found, err := s.load(ctx, orbitID, appID)
	if err != nil {
		s.log.Warn("moderation: reading settings", "app", appID, "err", err)
		return Verdict{}
	}
	if !found || (point == PointInput && !r.Input) || (point == PointOutput && !r.Output) {
		return Verdict{}
	}
	return s.run(ctx, orbitID, r, point, text)
}

// Test checks text against the saved settings of an app whether or not the
// point is switched on; the console's "try it" uses it. A checker failure is
// returned as the verdict's Err.
func (s *Service) Test(ctx context.Context, orbitID, actor, appID, point, text string) (Verdict, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return Verdict{}, err
	}
	if err := s.appExists(ctx, orbitID, appID); err != nil {
		return Verdict{}, err
	}
	if point != PointInput && point != PointOutput {
		return Verdict{}, validation("point", "invalid", "point is input or output")
	}
	if strings.TrimSpace(text) == "" {
		return Verdict{}, validation("text", "required", "type a text to check")
	}
	r, _, err := s.load(ctx, orbitID, appID)
	if err != nil {
		return Verdict{}, err
	}
	reason, flagged, err := s.decide(ctx, orbitID, r, point, text)
	v := Verdict{Flagged: flagged, Reason: reason}
	if err != nil {
		v.Err = err.Error()
	}
	if flagged {
		v.Reply = r.preset()
	}
	return v, nil
}

func (s *Service) run(ctx context.Context, orbitID string, r *row, point, text string) Verdict {
	reason, flagged, err := s.decide(ctx, orbitID, r, point, text)
	if err != nil {
		s.log.Warn("moderation: the checker failed", "app", r.AppID, "provider", r.Provider, "point", point, "err", err)
		v := Verdict{Err: err.Error()}
		if r.FailClosed {
			v.Flagged, v.Reply, v.Reason = true, r.preset(), "moderation_unavailable"
		}
		return v
	}
	if !flagged {
		return Verdict{}
	}
	return Verdict{Flagged: true, Reply: r.preset(), Reason: reason}
}

func (s *Service) decide(ctx context.Context, orbitID string, r *row, point, text string) (reason string, flagged bool, err error) {
	if strings.TrimSpace(text) == "" {
		return "", false, nil
	}
	switch r.Provider {
	case ProviderKeywords:
		if w := MatchKeyword(r.Keywords, text); w != "" {
			return "keyword: " + w, true, nil
		}
		return "", false, nil
	case ProviderModel:
		if s.models == nil {
			return "", false, errors.New("model moderation is not available")
		}
		if r.CredentialID == "" {
			return "", false, errors.New("no provider is chosen")
		}
		cctx, cancel := context.WithTimeout(ctx, checkTimeout)
		defer cancel()
		f, why, err := s.models.Moderate(cctx, orbitID, r.CredentialID, r.Model, clipRunes(text, maxCheckedRunes))
		return why, f, err
	case ProviderAPI:
		return s.callAPI(ctx, orbitID, r, point, text)
	}
	return "", false, fmt.Errorf("unknown provider %q", r.Provider)
}

func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// callAPI speaks Mercury's moderation protocol to the app's endpoint.
func (s *Service) callAPI(ctx context.Context, orbitID string, r *row, point, text string) (string, bool, error) {
	if r.URL == "" {
		return "", false, errors.New("no address is set")
	}
	var key string
	if len(r.keyEnc) > 0 {
		dek, err := s.wrappedDEK(ctx, orbitID)
		if err != nil {
			return "", false, err
		}
		plain, err := s.keys.Decrypt(dek, r.keyEnc, keyAD(r.AppID))
		if err != nil {
			return "", false, errors.New("the stored key cannot be read")
		}
		key = string(plain)
	}
	body, _ := json.Marshal(map[string]string{"point": point, "text": clipRunes(text, maxCheckedRunes), "app_id": r.AppID})
	cctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, r.URL, bytes.NewReader(body))
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", false, shortErr(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 != 2 {
		return "", false, fmt.Errorf("the endpoint answered %d", resp.StatusCode)
	}
	var out struct {
		Flagged *bool  `json:"flagged"`
		Reason  string `json:"reason"`
	}
	if err := json.Unmarshal(data, &out); err != nil || out.Flagged == nil {
		return "", false, errors.New(`the endpoint's answer is not {"flagged": bool}`)
	}
	reason := strings.TrimSpace(out.Reason)
	if utf8.RuneCountInString(reason) > 200 {
		reason = string([]rune(reason)[:200])
	}
	return reason, *out.Flagged, nil
}

// shortErr keeps the cause of a transport error without the request URL.
func shortErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// MatchKeyword returns the first keyword found in text as a whole word or
// phrase, ignoring case; "" when none is. Whitespace runs match each other.
func MatchKeyword(keywords []string, text string) string {
	hay := strings.ToLower(strings.Join(strings.Fields(text), " "))
	for _, k := range keywords {
		needle := strings.ToLower(strings.Join(strings.Fields(k), " "))
		if needle == "" {
			continue
		}
		for from := 0; from <= len(hay)-len(needle); {
			i := strings.Index(hay[from:], needle)
			if i < 0 {
				break
			}
			i += from
			end := i + len(needle)
			if boundaryBefore(hay, i, needle) && boundaryAfter(hay, end, needle) {
				return k
			}
			from = i + 1
		}
	}
	return ""
}

func isWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' }

// A boundary is needed only where the keyword itself starts or ends with a
// word character: "c++" ends with a symbol and needs none there.
func boundaryBefore(hay string, i int, needle string) bool {
	first, _ := utf8.DecodeRuneInString(needle)
	if !isWord(first) || i == 0 {
		return true
	}
	prev, _ := utf8.DecodeLastRuneInString(hay[:i])
	return !isWord(prev)
}

func boundaryAfter(hay string, end int, needle string) bool {
	last, _ := utf8.DecodeLastRuneInString(needle)
	if !isWord(last) || end >= len(hay) {
		return true
	}
	next, _ := utf8.DecodeRuneInString(hay[end:])
	return !isWord(next)
}
