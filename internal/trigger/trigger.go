// Package trigger starts flows without a person: on a schedule (cron in a
// time zone) or when another program calls a webhook. Only the published
// version of a flow of kind "flow" runs; chat flows need a conversation and
// are left out. Runs land in the flow's normal run history with the source
// "trigger" and the end user "trigger:<id>". docs/triggers.md has the rules.
package trigger

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // time zones on systems without a zoneinfo database
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/robfig/cron/v3"

	"mercury/internal/flow"
	"mercury/internal/identity"
	"mercury/internal/jobs"
	"mercury/internal/secrets"
	"mercury/internal/store"
)

// Kinds of triggers.
const (
	KindSchedule = "schedule"
	KindWebhook  = "webhook"
)

const (
	// JobKind is the queue job that runs one scheduled firing.
	JobKind = "flow.trigger"
	// Source is the flow_runs.source of runs started by a trigger.
	Source = "trigger"
	// MaxPerFlow bounds the triggers of one flow.
	MaxPerFlow = 20
	// MaxBody is the largest webhook body.
	MaxBody = 256 << 10
	// SignatureHeader carries "sha256=<hex>": the HMAC-SHA256, with the
	// secret, of the timestamp, a dot and the raw body.
	SignatureHeader = "X-Mercury-Signature"
	// TimestampHeader carries the Unix time in seconds when the call was
	// signed. Calls more than SignatureWindow away from the server's clock
	// are refused, and a signature is accepted only once.
	TimestampHeader = "X-Mercury-Timestamp"
	// SignatureWindow is how far a signed call's time may be from now.
	SignatureWindow = 5 * time.Minute
	// TokenPrefix starts every webhook URL token; SecretPrefix every signing secret.
	TokenPrefix  = "wh_"
	SecretPrefix = "whsec_"
)

// Errors with their own meaning for the API.
var (
	ErrUnknownHook  = errors.New("no such webhook, or it is turned off")
	ErrBadSignature = errors.New("the signature does not match the body")
	ErrStale        = errors.New("the call's timestamp is missing or more than 5 minutes away from the server's clock")
	ErrReplay       = errors.New("this signed call was already accepted")
	ErrBadBody      = errors.New("the body must be a JSON object")
	ErrChatFlow     = errors.New("chat flows cannot be started by triggers")
	ErrTooMany      = fmt.Errorf("a flow has at most %d triggers", MaxPerFlow)
)

// Roles answers "what is this account's role in this orbit".
type Roles interface {
	Role(ctx context.Context, orbitID, accountID string) (string, error)
}

// Flows reads a flow's published form and runs its published version;
// *flow.Service is one.
type Flows interface {
	LiveForm(ctx context.Context, orbitID, flowID string) (*flow.AppForm, error)
	RunAsApp(ctx context.Context, orbitID, flowID, source, endUser string, in flow.RunInput,
		onStart func(runID, conversationID string) error, onEvent func(flow.Event)) (*flow.RunResult, error)
}

// Queue takes jobs; *jobs.Queue is one.
type Queue interface {
	Enqueue(ctx context.Context, kind string, payload any, opt jobs.EnqueueOptions) (string, error)
}

var rank = map[string]int{identity.RoleViewer: 1, identity.RoleEditor: 2, identity.RoleAdmin: 3, identity.RoleOwner: 4}

// Trigger is a trigger as the console sees it. Webhook tokens and secrets are
// never shown again after they are issued.
type Trigger struct {
	ID          string         `json:"id"`
	FlowID      string         `json:"flow_id"`
	Kind        string         `json:"kind"`
	Name        string         `json:"name"`
	Enabled     bool           `json:"enabled"`
	Cron        string         `json:"cron,omitempty"`
	Timezone    string         `json:"timezone,omitempty"`
	Inputs      map[string]any `json:"inputs"`
	TokenPrefix string         `json:"token_prefix,omitempty"`
	Signed      bool           `json:"signed"`
	NextRunAt   *time.Time     `json:"next_run_at,omitempty"`
	LastRunAt   *time.Time     `json:"last_run_at,omitempty"`
	LastRunID   string         `json:"last_run_id,omitempty"`
	LastStatus  string         `json:"last_status,omitempty"`
	LastError   string         `json:"last_error,omitempty"`
	CreatedBy   string         `json:"created_by"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
}

// Credentials are a webhook's URL token and signing secret, shown once.
type Credentials struct {
	Token  string `json:"token"`
	Secret string `json:"secret,omitempty"`
}

// Input creates or changes a trigger. Nil fields keep their value.
type Input struct {
	Kind     string          `json:"kind"`
	Name     *string         `json:"name"`
	Enabled  *bool           `json:"enabled"`
	Cron     *string         `json:"cron"`
	Timezone *string         `json:"timezone"`
	Inputs   *map[string]any `json:"inputs"`
	// Signed asks for a signing secret (webhooks only).
	Signed *bool `json:"signed"`
}

// Options tune the service.
type Options struct {
	Log *slog.Logger
	Now func() time.Time
	// Tick is how often due schedules are checked (15 s by default).
	Tick time.Duration
}

// Service stores triggers, fires due schedules and answers webhooks.
type Service struct {
	db    *store.DB
	keys  *secrets.Keyring
	roles Roles
	flows Flows
	queue Queue
	log   *slog.Logger
	now   func() time.Time
	tick  time.Duration
	// seen holds signatures accepted within the window, so a captured call
	// cannot be sent again.
	seenMu sync.Mutex
	seen   map[string]time.Time
}

// New creates the service.
func New(db *store.DB, keys *secrets.Keyring, roles Roles, flows Flows, queue Queue, o Options) *Service {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Tick <= 0 {
		o.Tick = 15 * time.Second
	}
	return &Service{db: db, keys: keys, roles: roles, flows: flows, queue: queue, log: o.Log, now: o.Now, tick: o.Tick}
}

func newID() string { return uuid.Must(uuid.NewV7()).String() }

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

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return identity.ErrNotFound
	}
	return err
}

// ---- schedules ----

// parseSchedule checks a cron spec and a time zone. Specs are 5-field cron
// or descriptors (@hourly, @daily, @every 2h); a trigger fires at most once
// a minute.
func parseSchedule(spec, tz string) (cron.Schedule, *time.Location, error) {
	spec = strings.TrimSpace(spec)
	switch {
	case spec == "":
		return nil, nil, validation("cron", "required", "give a schedule, for example 0 9 * * *")
	case len(spec) > 100:
		return nil, nil, validation("cron", "too_long", "at most 100 characters")
	case strings.Contains(spec, "TZ="):
		return nil, nil, validation("cron", "invalid", "set the time zone in its own field")
	}
	sched, err := cron.ParseStandard(spec)
	if err != nil {
		return nil, nil, validation("cron", "invalid", err.Error())
	}
	if d, ok := sched.(cron.ConstantDelaySchedule); ok && d.Delay < time.Minute {
		return nil, nil, validation("cron", "too_often", "a trigger runs at most once a minute")
	}
	tz = strings.TrimSpace(tz)
	if tz == "" {
		tz = "UTC"
	}
	if tz == "Local" {
		return nil, nil, validation("timezone", "invalid", "give a time zone name such as Europe/Moscow")
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, nil, validation("timezone", "invalid", "unknown time zone "+tz)
	}
	return sched, loc, nil
}

// nextRun is the first firing after t, in the trigger's time zone. A spec
// without a zone of its own follows the zone of the time it is given.
func nextRun(sched cron.Schedule, loc *time.Location, t time.Time) time.Time {
	return sched.Next(t.In(loc))
}

func millis(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMilli()
}

// ---- console ----

const columns = `id, flow_id, kind, name, enabled, cron_spec, timezone, inputs_json, token_prefix, secret_sealed IS NOT NULL,
	next_run_at, last_run_at, COALESCE(last_run_id, ''), last_status, last_error, created_by, created_at, updated_at FROM flow_triggers`

type scanner interface{ Scan(...any) error }

func scan(r scanner) (*Trigger, error) {
	var t Trigger
	var inputs string
	var next, last sql.NullInt64
	var created, updated int64
	if err := r.Scan(&t.ID, &t.FlowID, &t.Kind, &t.Name, &t.Enabled, &t.Cron, &t.Timezone, &inputs, &t.TokenPrefix, &t.Signed,
		&next, &last, &t.LastRunID, &t.LastStatus, &t.LastError, &t.CreatedBy, &created, &updated); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(inputs), &t.Inputs)
	if t.Inputs == nil {
		t.Inputs = map[string]any{}
	}
	if next.Valid && t.Kind == KindSchedule {
		v := time.UnixMilli(next.Int64)
		t.NextRunAt = &v
	}
	if last.Valid {
		v := time.UnixMilli(last.Int64)
		t.LastRunAt = &v
	}
	if t.Kind == KindWebhook {
		t.Cron, t.Timezone = "", ""
	}
	t.CreatedAt, t.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
	return &t, nil
}

// flowState says whether a flow of the orbit exists, its kind and whether it
// has a published version.
func (s *Service) flowState(ctx context.Context, orbitID, flowID string) (kind string, live bool, err error) {
	err = s.db.R.QueryRowContext(ctx, `SELECT kind, live_version_id IS NOT NULL FROM flows WHERE id = ? AND orbit_id = ?`, flowID, orbitID).
		Scan(&kind, &live)
	return kind, live, notFound(err)
}

// List returns a flow's triggers, oldest first.
func (s *Service) List(ctx context.Context, orbitID, actor, flowID string) ([]Trigger, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if _, _, err := s.flowState(ctx, orbitID, flowID); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+columns+` WHERE flow_id = ? AND orbit_id = ? ORDER BY created_at LIMIT 100`, flowID, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Trigger{}
	for rows.Next() {
		t, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

func (s *Service) get(ctx context.Context, orbitID, flowID, id string) (*Trigger, error) {
	t, err := scan(s.db.R.QueryRowContext(ctx, `SELECT `+columns+` WHERE id = ? AND flow_id = ? AND orbit_id = ?`, id, flowID, orbitID))
	return t, notFound(err)
}

// Get returns one trigger.
func (s *Service) Get(ctx context.Context, orbitID, actor, flowID, id string) (*Trigger, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	return s.get(ctx, orbitID, flowID, id)
}

func cleanName(v string) (string, error) {
	v = strings.TrimSpace(v)
	if utf8.RuneCountInString(v) > 80 {
		return "", validation("name", "too_long", "at most 80 characters")
	}
	return v, nil
}

// runnable refuses chat flows and flows without a published version.
func (s *Service) runnable(ctx context.Context, orbitID, flowID string) error {
	kind, live, err := s.flowState(ctx, orbitID, flowID)
	if err != nil {
		return err
	}
	if kind != "flow" {
		return ErrChatFlow
	}
	if !live {
		return flow.ErrNotPublished
	}
	return nil
}

// checkInputs tests fixed inputs against the live start form. A schedule's
// inputs are all a run gets, so required fields must be there; a webhook's
// are defaults under the body, so only the given ones are checked.
func (s *Service) checkInputs(ctx context.Context, orbitID, flowID, kind string, in map[string]any) error {
	if len(in) > 40 {
		return validation("inputs", "too_many", "at most 40 inputs")
	}
	if raw, _ := json.Marshal(in); len(raw) > 64<<10 {
		return validation("inputs", "too_long", "fixed inputs take at most 64 KB")
	}
	form, err := s.flows.LiveForm(ctx, orbitID, flowID)
	if err != nil {
		return err
	}
	fields := map[string]flow.InputField{}
	for _, f := range form.Inputs {
		fields[f.Name] = f
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if _, ok := fields[k]; !ok {
			return validation("inputs."+k, "unknown", "the start step has no field "+k)
		}
	}
	check := form
	if kind == KindWebhook {
		check = &flow.AppForm{Kind: form.Kind}
		for _, k := range keys {
			f := fields[k]
			f.Required = false
			check.Inputs = append(check.Inputs, f)
		}
	}
	if err := check.Check(in); err != nil {
		var ie *flow.InputError
		if errors.As(err, &ie) {
			return validation("inputs."+ie.Field, ie.Reason, err.Error())
		}
		return err
	}
	return nil
}

func randomString(prefix string, n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

func tokenHash(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

func secretAD(id string) []byte { return []byte("flow_trigger:" + id) }

func (s *Service) dek(ctx context.Context, orbitID string) ([]byte, error) {
	var dek []byte
	err := s.db.R.QueryRowContext(ctx, `SELECT wrapped_dek FROM secrets_keys WHERE orbit_id = ?`, orbitID).Scan(&dek)
	if err != nil {
		return nil, fmt.Errorf("orbit data key: %w", err)
	}
	return dek, nil
}

// issue makes a new URL token and, when signed, a signing secret sealed with
// the orbit's data key.
func (s *Service) issue(ctx context.Context, orbitID, id string, signed bool) (*Credentials, []byte, []byte, error) {
	c := &Credentials{Token: randomString(TokenPrefix, 24)}
	var sealed []byte
	if signed {
		c.Secret = randomString(SecretPrefix, 24)
		dek, err := s.dek(ctx, orbitID)
		if err != nil {
			return nil, nil, nil, err
		}
		if sealed, err = s.keys.Encrypt(dek, []byte(c.Secret), secretAD(id)); err != nil {
			return nil, nil, nil, err
		}
	}
	return c, tokenHash(c.Token), sealed, nil
}

func tokenPrefix(token string) string { return token[:len(TokenPrefix)+6] }

// Create adds a trigger to a published flow. A webhook comes back with its
// credentials, which are not shown again.
func (s *Service) Create(ctx context.Context, orbitID, actor, flowID string, in Input) (*Trigger, *Credentials, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, nil, err
	}
	if err := s.runnable(ctx, orbitID, flowID); err != nil {
		return nil, nil, err
	}
	if in.Kind != KindSchedule && in.Kind != KindWebhook {
		return nil, nil, validation("kind", "invalid", "kind is schedule or webhook")
	}
	name := ""
	if in.Name != nil {
		var err error
		if name, err = cleanName(*in.Name); err != nil {
			return nil, nil, err
		}
	}
	inputs := map[string]any{}
	if in.Inputs != nil && *in.Inputs != nil {
		inputs = *in.Inputs
	}
	if err := s.checkInputs(ctx, orbitID, flowID, in.Kind, inputs); err != nil {
		return nil, nil, err
	}
	enabled := in.Enabled == nil || *in.Enabled
	id, now := newID(), s.now()
	spec, tz := "", "UTC"
	var next any
	var creds *Credentials
	var hash, sealed []byte
	prefix := ""
	switch in.Kind {
	case KindSchedule:
		if in.Cron != nil {
			spec = strings.TrimSpace(*in.Cron)
		}
		if in.Timezone != nil {
			tz = strings.TrimSpace(*in.Timezone)
		}
		sched, loc, err := parseSchedule(spec, tz)
		if err != nil {
			return nil, nil, err
		}
		tz = loc.String()
		n := nextRun(sched, loc, now)
		if n.IsZero() {
			return nil, nil, validation("cron", "never", "this schedule never comes round")
		}
		next = n.UnixMilli()
		if name == "" {
			name = spec
		}
	case KindWebhook:
		if in.Cron != nil && strings.TrimSpace(*in.Cron) != "" {
			return nil, nil, validation("cron", "invalid", "a webhook has no schedule")
		}
		var err error
		if creds, hash, sealed, err = s.issue(ctx, orbitID, id, in.Signed == nil || *in.Signed); err != nil {
			return nil, nil, err
		}
		prefix = tokenPrefix(creds.Token)
		if name == "" {
			name = "Webhook"
		}
	}
	raw, _ := json.Marshal(inputs)
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM flow_triggers WHERE flow_id = ?`, flowID).Scan(&n); err != nil {
			return err
		}
		if n >= MaxPerFlow {
			return ErrTooMany
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO flow_triggers(id, orbit_id, flow_id, kind, name, enabled, cron_spec, timezone, inputs_json,
			token_hash, token_prefix, secret_sealed, next_run_at, created_by, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, orbitID, flowID, in.Kind, name, enabled, spec, tz, string(raw), hash, prefix, sealed, next, actor, now.UnixMilli(), now.UnixMilli())
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	t, err := s.get(ctx, orbitID, flowID, id)
	return t, creds, err
}

// Update changes a trigger's name, switch, schedule or fixed inputs.
// Turning a schedule on, or changing it, counts the next run from now.
func (s *Service) Update(ctx context.Context, orbitID, actor, flowID, id string, in Input) (*Trigger, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	cur, err := s.get(ctx, orbitID, flowID, id)
	if err != nil {
		return nil, err
	}
	if in.Kind != "" && in.Kind != cur.Kind {
		return nil, validation("kind", "immutable", "the kind of a trigger cannot change")
	}
	name, enabled, spec, tz, inputs := cur.Name, cur.Enabled, cur.Cron, cur.Timezone, cur.Inputs
	if in.Name != nil {
		if name, err = cleanName(*in.Name); err != nil {
			return nil, err
		}
		if name == "" {
			name = cur.Name
		}
	}
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	if in.Inputs != nil {
		inputs = map[string]any{}
		if *in.Inputs != nil {
			inputs = *in.Inputs
		}
		if err := s.checkInputs(ctx, orbitID, flowID, cur.Kind, inputs); err != nil {
			return nil, err
		}
	}
	if in.Signed != nil && *in.Signed != cur.Signed {
		return nil, validation("signed", "use_rotate", "issue a new address to add or drop the signing secret")
	}
	var next any
	reschedule := false
	if cur.Kind == KindSchedule {
		if in.Cron != nil {
			spec = *in.Cron
		}
		if in.Timezone != nil {
			tz = *in.Timezone
		}
		sched, loc, err := parseSchedule(spec, tz)
		if err != nil {
			return nil, err
		}
		spec, tz = strings.TrimSpace(spec), loc.String()
		if (enabled && !cur.Enabled) || spec != cur.Cron || tz != cur.Timezone {
			reschedule = true
			n := nextRun(sched, loc, s.now())
			if n.IsZero() {
				return nil, validation("cron", "never", "this schedule never comes round")
			}
			next = n.UnixMilli()
		}
	} else if (in.Cron != nil && *in.Cron != "") || (in.Timezone != nil && *in.Timezone != "") {
		return nil, validation("cron", "invalid", "a webhook has no schedule")
	}
	raw, _ := json.Marshal(inputs)
	_, err = s.db.W.ExecContext(ctx, `UPDATE flow_triggers SET name = ?, enabled = ?, cron_spec = ?, timezone = ?, inputs_json = ?,
		next_run_at = CASE WHEN ? THEN ? ELSE next_run_at END, updated_at = ? WHERE id = ? AND flow_id = ? AND orbit_id = ?`,
		name, enabled, spec, tz, string(raw), reschedule, next, s.now().UnixMilli(), id, flowID, orbitID)
	if err != nil {
		return nil, err
	}
	return s.get(ctx, orbitID, flowID, id)
}

// Delete removes a trigger; a webhook's address stops working at once.
func (s *Service) Delete(ctx context.Context, orbitID, actor, flowID, id string) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return err
	}
	res, err := s.db.W.ExecContext(ctx, `DELETE FROM flow_triggers WHERE id = ? AND flow_id = ? AND orbit_id = ?`, id, flowID, orbitID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return identity.ErrNotFound
	}
	return nil
}

// Rotate gives a webhook a new address and, if it is signed, a new secret;
// the old ones stop working at once. signed, when set, adds or drops the
// signing secret.
func (s *Service) Rotate(ctx context.Context, orbitID, actor, flowID, id string, signed *bool) (*Trigger, *Credentials, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, nil, err
	}
	cur, err := s.get(ctx, orbitID, flowID, id)
	if err != nil {
		return nil, nil, err
	}
	if cur.Kind != KindWebhook {
		return nil, nil, validation("kind", "not_webhook", "only a webhook has an address to replace")
	}
	sign := cur.Signed
	if signed != nil {
		sign = *signed
	}
	creds, hash, sealed, err := s.issue(ctx, orbitID, id, sign)
	if err != nil {
		return nil, nil, err
	}
	_, err = s.db.W.ExecContext(ctx, `UPDATE flow_triggers SET token_hash = ?, token_prefix = ?, secret_sealed = ?, updated_at = ?
		WHERE id = ? AND flow_id = ? AND orbit_id = ?`, hash, tokenPrefix(creds.Token), sealed, s.now().UnixMilli(), id, flowID, orbitID)
	if err != nil {
		return nil, nil, err
	}
	t, err := s.get(ctx, orbitID, flowID, id)
	return t, creds, err
}

// ---- recording runs ----

func (s *Service) markStarted(triggerID, runID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := s.db.W.ExecContext(ctx, `UPDATE flow_triggers SET last_run_at = ?, last_run_id = ?, last_status = 'running', last_error = '' WHERE id = ?`,
		s.now().UnixMilli(), runID, triggerID)
	if err != nil {
		s.log.Warn("triggers: recording run start", "trigger", triggerID, "err", err)
	}
}

// record notes how a firing ended: a finished run, or why none started.
func (s *Service) record(triggerID string, res *flow.RunResult, runErr error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var err error
	if res != nil {
		// Only the latest run speaks for the trigger: an older one that
		// finishes late does not overwrite it.
		_, err = s.db.W.ExecContext(ctx, `UPDATE flow_triggers SET last_status = ?, last_error = ? WHERE id = ? AND last_run_id = ?`,
			res.Status, clip(res.Error), triggerID, res.RunID)
	} else {
		status := "failed"
		if errors.Is(runErr, flow.ErrNotPublished) || errors.Is(runErr, ErrChatFlow) {
			status = "skipped"
		}
		_, err = s.db.W.ExecContext(ctx, `UPDATE flow_triggers SET last_run_at = ?, last_run_id = NULL, last_status = ?, last_error = ? WHERE id = ?`,
			s.now().UnixMilli(), status, clip(runErr.Error()), triggerID)
	}
	if err != nil {
		s.log.Warn("triggers: recording run", "trigger", triggerID, "err", err)
	}
}

// RunEnded hears about a triggered run that went on after waiting for a
// person (flow.Service.OnFinish), so the trigger shows how it ended, not
// "waiting" forever. Runs started by anything else are ignored.
func (s *Service) RunEnded(e flow.RunEnd) {
	id, ok := strings.CutPrefix(e.EndUser, "trigger:")
	if e.Source != Source || !ok || id == "" || e.Result == nil {
		return
	}
	s.record(id, e.Result, nil)
}

func clip(v string) string {
	if len(v) <= 1000 {
		return v
	}
	cut := 1000
	for cut > 0 && !utf8.RuneStart(v[cut]) {
		cut--
	}
	return v[:cut]
}

// ---- webhooks ----

// Verify checks a "sha256=<hex>" signature of timestamp and body in
// constant time.
func Verify(secret, timestamp string, body []byte, header string) bool {
	hexSig, ok := strings.CutPrefix(strings.TrimSpace(header), "sha256=")
	if !ok {
		return false
	}
	got, err := hex.DecodeString(hexSig)
	if err != nil {
		return false
	}
	return hmac.Equal(got, Sign(secret, timestamp, body))
}

// Sign is the HMAC-SHA256, with secret, of the timestamp, a dot and body.
func Sign(secret, timestamp string, body []byte) []byte {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(timestamp))
	m.Write([]byte{'.'})
	m.Write(body)
	return m.Sum(nil)
}

// fresh tells whether a signed call's time is within the window.
func (s *Service) fresh(timestamp string) bool {
	sec, err := strconv.ParseInt(strings.TrimSpace(timestamp), 10, 64)
	if err != nil {
		return false
	}
	d := s.now().Sub(time.Unix(sec, 0))
	return d <= SignatureWindow && d >= -SignatureWindow
}

// firstUse records a signature and tells whether it is new. Entries older
// than twice the window are dropped: the timestamp check refuses them anyway.
func (s *Service) firstUse(sig string) bool {
	key := strings.ToLower(strings.TrimSpace(sig))
	now := s.now()
	s.seenMu.Lock()
	defer s.seenMu.Unlock()
	if s.seen == nil {
		s.seen = map[string]time.Time{}
	}
	if _, ok := s.seen[key]; ok {
		return false
	}
	if len(s.seen) >= 1024 {
		for k, t := range s.seen {
			if now.Sub(t) > 2*SignatureWindow {
				delete(s.seen, k)
			}
		}
	}
	s.seen[key] = now
	return true
}

// forget drops a recorded signature, so a call whose run never started can
// be retried as-is.
func (s *Service) forget(sig string) {
	key := strings.ToLower(strings.TrimSpace(sig))
	s.seenMu.Lock()
	delete(s.seen, key)
	s.seenMu.Unlock()
}

// Fire answers a webhook call: it checks the token and the signature, maps
// the body's keys onto the start form and starts a run. It returns once the
// run is recorded, with its ID; the run goes on in the background.
func (s *Service) Fire(ctx context.Context, token, signature, timestamp string, body []byte) (_ string, fireErr error) {
	if !strings.HasPrefix(token, TokenPrefix) || len(token) > 100 {
		return "", ErrUnknownHook
	}
	var id, orbitID, flowID, inputsJSON string
	var enabled bool
	var sealed []byte
	err := s.db.R.QueryRowContext(ctx, `SELECT id, orbit_id, flow_id, enabled, inputs_json, secret_sealed FROM flow_triggers
		WHERE token_hash = ? AND kind = 'webhook'`, tokenHash(token)).Scan(&id, &orbitID, &flowID, &enabled, &inputsJSON, &sealed)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !enabled) {
		return "", ErrUnknownHook
	}
	if err != nil {
		return "", err
	}
	if sealed != nil {
		dek, err := s.dek(ctx, orbitID)
		if err != nil {
			return "", err
		}
		secret, err := s.keys.Decrypt(dek, sealed, secretAD(id))
		if err != nil {
			return "", err
		}
		if !Verify(string(secret), timestamp, body, signature) {
			return "", ErrBadSignature
		}
		if !s.fresh(timestamp) {
			return "", ErrStale
		}
		// Reserved before the start, so concurrent duplicates are refused;
		// released if no run started, so the caller can retry (503 busy).
		if !s.firstUse(signature) {
			return "", ErrReplay
		}
		defer func() {
			if fireErr != nil {
				s.forget(signature)
			}
		}()
	}
	payload := map[string]any{}
	if trimmed := strings.TrimSpace(string(body)); trimmed != "" {
		if err := json.Unmarshal([]byte(trimmed), &payload); err != nil || payload == nil {
			return "", ErrBadBody
		}
	}
	form, err := s.flows.LiveForm(ctx, orbitID, flowID)
	if err != nil {
		return "", err
	}
	if form.Kind != "flow" {
		return "", ErrChatFlow
	}
	inputs := map[string]any{}
	_ = json.Unmarshal([]byte(inputsJSON), &inputs)
	for _, f := range form.Inputs {
		if v, ok := payload[f.Name]; ok {
			inputs[f.Name] = v
		}
	}

	type started struct {
		runID string
		err   error
	}
	ch := make(chan started, 1)
	go func() {
		res, err := s.flows.RunAsApp(context.WithoutCancel(ctx), orbitID, flowID, Source, "trigger:"+id, flow.RunInput{Inputs: inputs},
			func(runID, _ string) error {
				s.markStarted(id, runID)
				ch <- started{runID: runID}
				return nil
			}, nil)
		if err != nil {
			// The run never started: say why to the caller, and in the
			// console unless the server is just busy (the caller retries).
			if !errors.Is(err, flow.ErrBusy) {
				s.record(id, nil, err)
			}
			ch <- started{err: err}
			return
		}
		s.record(id, res, nil)
	}()
	r := <-ch
	return r.runID, r.err
}

// ---- schedule loop ----

// Run fires due schedules every tick until ctx is cancelled.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(s.tick)
	defer t.Stop()
	for {
		s.RunDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type due struct {
	id, orbitID, flowID, spec, tz string
	next                          int64
	kind                          string
	live                          bool
}

// RunDue claims every due schedule and queues a run for it. Several
// replicas may call it: a compare-and-set on next_run_at lets exactly one
// of them take each firing. Missed firings (the server was off) collapse
// into one.
func (s *Service) RunDue(ctx context.Context) {
	now := s.now()
	rows, err := s.db.R.QueryContext(ctx, `SELECT t.id, t.orbit_id, t.flow_id, t.cron_spec, t.timezone, t.next_run_at, f.kind, f.live_version_id IS NOT NULL
		FROM flow_triggers t JOIN flows f ON f.id = t.flow_id
		WHERE t.kind = 'schedule' AND t.enabled = 1 AND t.next_run_at <= ? ORDER BY t.next_run_at LIMIT 200`, now.UnixMilli())
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("triggers: due schedules", "err", err)
		}
		return
	}
	var list []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.id, &d.orbitID, &d.flowID, &d.spec, &d.tz, &d.next, &d.kind, &d.live); err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			s.log.Error("triggers: due schedules", "err", err)
			return
		}
		list = append(list, d)
	}
	_ = rows.Close()
	for _, d := range list {
		if err := s.claim(ctx, d, now); err != nil && ctx.Err() == nil {
			s.log.Error("triggers: firing", "trigger", d.id, "err", err)
		}
	}
}

type jobPayload struct {
	TriggerID   string `json:"trigger_id"`
	ScheduledAt int64  `json:"scheduled_at"`
}

func (s *Service) claim(ctx context.Context, d due, now time.Time) error {
	var next any
	if sched, loc, err := parseSchedule(d.spec, d.tz); err == nil {
		next = millis(nextRun(sched, loc, now))
	}
	// A spec that no longer parses or never comes round again leaves
	// next_run_at empty: the trigger stops until someone edits it.
	res, err := s.db.W.ExecContext(ctx, `UPDATE flow_triggers SET next_run_at = ? WHERE id = ? AND next_run_at = ? AND enabled = 1`,
		next, d.id, d.next)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil // another replica took this firing, or it was just turned off
	}
	switch {
	case d.kind != "flow":
		s.record(d.id, nil, ErrChatFlow)
		return nil
	case !d.live:
		s.record(d.id, nil, flow.ErrNotPublished)
		return nil
	}
	_, err = s.queue.Enqueue(ctx, JobKind, jobPayload{TriggerID: d.id, ScheduledAt: d.next},
		jobs.EnqueueOptions{DedupeKey: fmt.Sprintf("trigger:%s:%d", d.id, d.next), MaxAttempts: 3})
	return err
}

// HandleJob runs one scheduled firing (the JobKind job). A busy server is
// retried by the queue; any other outcome is recorded on the trigger.
func (s *Service) HandleJob(ctx context.Context, job jobs.Job) error {
	var p jobPayload
	if err := json.Unmarshal(job.Payload, &p); err != nil {
		return jobs.Permanent(err)
	}
	var orbitID, flowID, inputsJSON string
	var enabled bool
	err := s.db.R.QueryRowContext(ctx, `SELECT orbit_id, flow_id, enabled, inputs_json FROM flow_triggers WHERE id = ? AND kind = 'schedule'`, p.TriggerID).
		Scan(&orbitID, &flowID, &enabled, &inputsJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // deleted since
	}
	if err != nil {
		return err
	}
	if !enabled {
		return nil
	}
	inputs := map[string]any{}
	_ = json.Unmarshal([]byte(inputsJSON), &inputs)
	res, err := s.flows.RunAsApp(ctx, orbitID, flowID, Source, "trigger:"+p.TriggerID, flow.RunInput{Inputs: inputs},
		func(runID, _ string) error {
			s.markStarted(p.TriggerID, runID)
			return nil
		}, nil)
	if err != nil {
		if errors.Is(err, flow.ErrBusy) && job.Attempt < job.MaxAttempts {
			return err
		}
		if ctx.Err() != nil {
			return err // shutting down: let the queue try again
		}
		s.record(p.TriggerID, nil, err)
		return nil
	}
	s.record(p.TriggerID, res, nil)
	return nil
}
