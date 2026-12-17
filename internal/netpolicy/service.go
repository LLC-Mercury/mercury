package netpolicy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"mercury/internal/identity"
	"mercury/internal/store"
)

// The access points of an app that a policy can guard.
const (
	PointWeb     = "web"     // the public page and the API calls it makes (/c/{code}, /api/v1/public/{code}/...)
	PointAPI     = "api"     // the Service API, called with an API key
	PointMCP     = "mcp"     // MCP endpoints: with an API key, and at the public link
	PointWebhook = "webhook" // webhook triggers of a flow
)

// PointEndpoint guards a plugin endpoint (/x/{token}). Its "app" is the
// endpoint itself (the ID of a plugin_endpoints row), so it is not in Points,
// which lists the points of assistants and flows.
const PointEndpoint = "endpoint"

// PointKnowledge guards the knowledge API (/api/v1/service/knowledge/...). Its
// "app" is the knowledge API key (the ID of a knowledge_keys row): each key can
// have its own allowlist, so a system gets only the addresses it calls from.
const PointKnowledge = "knowledge"

// Points lists every access point of an assistant or a flow.
var Points = []string{PointWeb, PointAPI, PointMCP, PointWebhook}

// Limits keep the table and the per-request work small.
const (
	MaxPolicies       = 50
	MaxEntries        = 200
	MaxPoliciesPerApp = 10
	maxNameRunes      = 80
	maxNoteRunes      = 300
)

var (
	ErrNameTaken   = errors.New("a policy with this name already exists")
	ErrTooMany     = errors.New("too many IP policies")
	ErrTooManyUsed = errors.New("too many policies on one access point")
)

// Entry is one address or range of a policy.
type Entry struct {
	CIDR string `json:"cidr"`
	Note string `json:"note,omitempty"`
}

// Use says where a policy is applied.
type Use struct {
	AppID       string `json:"app_id"`
	AppName     string `json:"app_name"`
	AppKind     string `json:"app_kind"` // assistant | flow | endpoint (a plugin endpoint) | knowledge_key; AppID is the endpoint's or key's ID
	AccessPoint string `json:"access_point"`
}

// Policy is a named, reusable allowlist.
type Policy struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Note      string    `json:"note,omitempty"`
	Entries   []Entry   `json:"entries"`
	UsedBy    []Use     `json:"used_by"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Input creates or replaces a policy.
type Input struct {
	Name    string  `json:"name"`
	Note    string  `json:"note"`
	Entries []Entry `json:"entries"`
}

// Service keeps policies and decides requests.
type Service struct {
	db  *store.DB
	ids *identity.Service
	now func() time.Time

	gen   atomic.Uint64 // bumped on every local change; cached answers from before are dropped
	mu    sync.Mutex
	apps  map[string]cached[string]  // "code:x", "key:<hash>", "hook:<hash>" -> app id ("" = none)
	rules map[string]cached[ruleset] // app id + "\x00" + point
	any   cached[bool]               // is any policy applied anywhere
}

type cached[T any] struct {
	v   T
	exp time.Time
	gen uint64
}

type ruleset struct {
	guarded bool
	ranges  []netip.Prefix
}

const (
	rulesTTL = 5 * time.Second // other processes' changes show up this fast
	appsTTL  = time.Minute
	missTTL  = 10 * time.Second
	cacheMax = 8192
)

// New builds the service. now may be nil.
func New(db *store.DB, ids *identity.Service, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{db: db, ids: ids, now: now, apps: map[string]cached[string]{}, rules: map[string]cached[ruleset]{}}
}

func newID() string { return uuid.Must(uuid.NewV7()).String() }

func validation(field, reason, msg string) error {
	return &identity.ValidationError{Field: field, Reason: reason, Message: msg}
}

func (s *Service) admin(ctx context.Context, orbitID, actor string) error {
	role, err := s.ids.Role(ctx, orbitID, actor)
	if err != nil {
		return err
	}
	if role != identity.RoleOwner && role != identity.RoleAdmin {
		return identity.ErrForbidden
	}
	return nil
}

// clean validates input and returns the normalized entries.
func clean(in Input) (Input, []netip.Prefix, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Note = strings.TrimSpace(in.Note)
	if n := utf8.RuneCountInString(in.Name); n < 1 || n > maxNameRunes {
		return in, nil, validation("name", "invalid", fmt.Sprintf("name must be 1-%d characters", maxNameRunes))
	}
	if utf8.RuneCountInString(in.Note) > maxNoteRunes {
		return in, nil, validation("note", "too_long", fmt.Sprintf("note is longer than %d characters", maxNoteRunes))
	}
	if len(in.Entries) == 0 {
		return in, nil, validation("entries", "required", "add at least one address or range")
	}
	if len(in.Entries) > MaxEntries {
		return in, nil, validation("entries", "too_many", fmt.Sprintf("at most %d entries", MaxEntries))
	}
	out := make([]Entry, 0, len(in.Entries))
	ranges := make([]netip.Prefix, 0, len(in.Entries))
	seen := map[netip.Prefix]bool{}
	for i, e := range in.Entries {
		p, err := ParseEntry(e.CIDR)
		if err != nil {
			return in, nil, validation(fmt.Sprintf("entries.%d", i), "invalid", fmt.Sprintf("%q: %s", e.CIDR, err))
		}
		note := strings.TrimSpace(e.Note)
		if utf8.RuneCountInString(note) > 100 {
			return in, nil, validation(fmt.Sprintf("entries.%d", i), "too_long", "an entry's note is longer than 100 characters")
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, Entry{CIDR: p.String(), Note: note})
		ranges = append(ranges, p)
	}
	in.Entries = out
	return in, ranges, nil
}

type row struct {
	id, name, note, entries string
	created, updated        int64
}

func (r row) policy() (Policy, error) {
	p := Policy{ID: r.id, Name: r.name, Note: r.note, UsedBy: []Use{},
		CreatedAt: time.UnixMilli(r.created), UpdatedAt: time.UnixMilli(r.updated)}
	if err := json.Unmarshal([]byte(r.entries), &p.Entries); err != nil {
		return p, err
	}
	if p.Entries == nil {
		p.Entries = []Entry{}
	}
	return p, nil
}

// List returns the orbit's policies, each with the places it is used.
func (s *Service) List(ctx context.Context, orbitID, actor string) ([]Policy, error) {
	if err := s.admin(ctx, orbitID, actor); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, name, note, entries_json, created_at, updated_at FROM ip_policies WHERE orbit_id = ? ORDER BY name, id`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Policy{}
	idx := map[string]int{}
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.name, &r.note, &r.entries, &r.created, &r.updated); err != nil {
			return nil, err
		}
		p, err := r.policy()
		if err != nil {
			return nil, err
		}
		idx[p.ID] = len(out)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	use, err := s.db.R.QueryContext(ctx, `SELECT pa.policy_id, pa.app_id, pa.access_point,
			COALESCE(a.name, f.name, pc.name || ' / ' || pe.name, kk.name, ''),
			CASE WHEN a.id IS NOT NULL THEN 'assistant' WHEN f.id IS NOT NULL THEN 'flow' WHEN kk.id IS NOT NULL THEN 'knowledge_key' ELSE 'endpoint' END
		FROM ip_policy_apps pa
		LEFT JOIN assistants a ON a.id = pa.app_id
		LEFT JOIN flows f ON f.id = pa.app_id
		LEFT JOIN plugin_endpoints pe ON pe.id = pa.app_id
		LEFT JOIN connectors pc ON pc.id = pe.connector_id
		LEFT JOIN knowledge_keys kk ON kk.id = pa.app_id
		WHERE pa.orbit_id = ? AND (a.id IS NOT NULL OR f.id IS NOT NULL OR pe.id IS NOT NULL OR kk.id IS NOT NULL)
		ORDER BY 3, 2`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = use.Close() }()
	for use.Next() {
		var pid string
		var u Use
		if err := use.Scan(&pid, &u.AppID, &u.AccessPoint, &u.AppName, &u.AppKind); err != nil {
			return nil, err
		}
		if i, ok := idx[pid]; ok {
			out[i].UsedBy = append(out[i].UsedBy, u)
		}
	}
	return out, use.Err()
}

func (s *Service) one(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, orbitID, id string) (*Policy, error) {
	var r row
	err := q.QueryRowContext(ctx, `SELECT id, name, note, entries_json, created_at, updated_at FROM ip_policies WHERE id = ? AND orbit_id = ?`, id, orbitID).
		Scan(&r.id, &r.name, &r.note, &r.entries, &r.created, &r.updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, identity.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p, err := r.policy()
	return &p, err
}

// Get returns one policy.
func (s *Service) Get(ctx context.Context, orbitID, actor, id string) (*Policy, error) {
	if err := s.admin(ctx, orbitID, actor); err != nil {
		return nil, err
	}
	return s.one(ctx, s.db.R, orbitID, id)
}

// Create adds a policy.
func (s *Service) Create(ctx context.Context, orbitID, actor string, in Input) (*Policy, error) {
	if err := s.admin(ctx, orbitID, actor); err != nil {
		return nil, err
	}
	in, _, err := clean(in)
	if err != nil {
		return nil, err
	}
	ej, _ := json.Marshal(in.Entries)
	id, now := newID(), s.now().UnixMilli()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM ip_policies WHERE orbit_id = ?`, orbitID).Scan(&n); err != nil {
			return err
		}
		if n >= MaxPolicies {
			return ErrTooMany
		}
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM ip_policies WHERE orbit_id = ? AND name = ?`, orbitID, in.Name).Scan(&one)
		if err == nil {
			return ErrNameTaken
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO ip_policies(id, orbit_id, name, note, entries_json, created_by, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			id, orbitID, in.Name, in.Note, string(ej), actor, now, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.gen.Add(1)
	return s.one(ctx, s.db.W, orbitID, id)
}

// Update replaces a policy's name, note and entries. Apps using it follow at once.
func (s *Service) Update(ctx context.Context, orbitID, actor, id string, in Input) (*Policy, error) {
	if err := s.admin(ctx, orbitID, actor); err != nil {
		return nil, err
	}
	in, _, err := clean(in)
	if err != nil {
		return nil, err
	}
	ej, _ := json.Marshal(in.Entries)
	now := s.now().UnixMilli()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var other string
		err := tx.QueryRowContext(ctx, `SELECT id FROM ip_policies WHERE orbit_id = ? AND name = ? AND id <> ?`, orbitID, in.Name, id).Scan(&other)
		if err == nil {
			return ErrNameTaken
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE ip_policies SET name = ?, note = ?, entries_json = ?, updated_at = ? WHERE id = ? AND orbit_id = ?`,
			in.Name, in.Note, string(ej), now, id, orbitID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return identity.ErrNotFound
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.gen.Add(1)
	return s.one(ctx, s.db.W, orbitID, id)
}

// Delete removes a policy and takes it off every access point.
func (s *Service) Delete(ctx context.Context, orbitID, actor, id string) error {
	if err := s.admin(ctx, orbitID, actor); err != nil {
		return err
	}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM ip_policy_apps WHERE policy_id = ? AND orbit_id = ?`, id, orbitID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM ip_policies WHERE id = ? AND orbit_id = ?`, id, orbitID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return identity.ErrNotFound
		}
		return nil
	})
	if err == nil {
		s.gen.Add(1)
	}
	return err
}

// appKind returns "assistant" or "flow" for an app of the orbit.
func (s *Service) appKind(ctx context.Context, orbitID, appID string) (string, error) {
	var n int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM assistants WHERE id = ? AND orbit_id = ?`, appID, orbitID).Scan(&n); err != nil {
		return "", err
	}
	if n > 0 {
		return "assistant", nil
	}
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM flows WHERE id = ? AND orbit_id = ?`, appID, orbitID).Scan(&n); err != nil {
		return "", err
	}
	if n > 0 {
		return "flow", nil
	}
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM plugin_endpoints WHERE id = ? AND orbit_id = ?`, appID, orbitID).Scan(&n); err != nil {
		return "", err
	}
	if n > 0 {
		return "endpoint", nil
	}
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM knowledge_keys WHERE id = ? AND orbit_id = ?`, appID, orbitID).Scan(&n); err != nil {
		return "", err
	}
	if n > 0 {
		return "knowledge_key", nil
	}
	return "", identity.ErrNotFound
}

// PointsFor lists the access points an app of that kind has.
func PointsFor(kind string) []string {
	if kind == "flow" {
		return Points
	}
	if kind == "endpoint" {
		return []string{PointEndpoint}
	}
	if kind == "knowledge_key" {
		return []string{PointKnowledge}
	}
	return []string{PointWeb, PointAPI, PointMCP}
}

func validPoint(kind, point string) bool {
	for _, p := range PointsFor(kind) {
		if p == point {
			return true
		}
	}
	return false
}

// Assignments are the policy IDs on each access point of an app.
type Assignments struct {
	Kind   string              `json:"kind"`
	Points []string            `json:"points"` // the access points this app has
	Policy map[string][]string `json:"policies"`
}

// AppAssignments says which policies guard each access point of an app.
func (s *Service) AppAssignments(ctx context.Context, orbitID, actor, appID string) (*Assignments, error) {
	if err := s.admin(ctx, orbitID, actor); err != nil {
		return nil, err
	}
	kind, err := s.appKind(ctx, orbitID, appID)
	if err != nil {
		return nil, err
	}
	a := &Assignments{Kind: kind, Points: PointsFor(kind), Policy: map[string][]string{}}
	for _, p := range a.Points {
		a.Policy[p] = []string{}
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT access_point, policy_id FROM ip_policy_apps WHERE app_id = ? AND orbit_id = ? ORDER BY created_at, policy_id`, appID, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var pt, pid string
		if err := rows.Scan(&pt, &pid); err != nil {
			return nil, err
		}
		if _, ok := a.Policy[pt]; ok {
			a.Policy[pt] = append(a.Policy[pt], pid)
		}
	}
	return a, rows.Err()
}

// SetAppPolicies replaces the policies on one access point of an app. An empty
// list opens the access point to everyone again.
func (s *Service) SetAppPolicies(ctx context.Context, orbitID, actor, appID, point string, policyIDs []string) error {
	if err := s.admin(ctx, orbitID, actor); err != nil {
		return err
	}
	kind, err := s.appKind(ctx, orbitID, appID)
	if err != nil {
		return err
	}
	if !validPoint(kind, point) {
		return validation("access_point", "invalid", "this app has no such access point")
	}
	uniq := make([]string, 0, len(policyIDs))
	seen := map[string]bool{}
	for _, id := range policyIDs {
		if !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	if len(uniq) > MaxPoliciesPerApp {
		return ErrTooManyUsed
	}
	now := s.now().UnixMilli()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		for _, id := range uniq {
			var one int
			err := tx.QueryRowContext(ctx, `SELECT 1 FROM ip_policies WHERE id = ? AND orbit_id = ?`, id, orbitID).Scan(&one)
			if errors.Is(err, sql.ErrNoRows) {
				return validation("policy_ids", "invalid", "unknown policy")
			}
			if err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM ip_policy_apps WHERE app_id = ? AND access_point = ? AND orbit_id = ?`, appID, point, orbitID); err != nil {
			return err
		}
		for _, id := range uniq {
			if _, err := tx.ExecContext(ctx, `INSERT INTO ip_policy_apps(policy_id, app_id, orbit_id, access_point, created_at) VALUES (?, ?, ?, ?, ?)`, id, appID, orbitID, point, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		s.gen.Add(1)
	}
	return err
}

// WouldAllow tells whether ip would pass the given policies (all of the
// orbit's own); an empty list allows everyone. The console uses it to warn
// before a change shuts the person making it out.
func (s *Service) WouldAllow(ctx context.Context, orbitID, actor string, policyIDs []string, ip netip.Addr) (bool, error) {
	if err := s.admin(ctx, orbitID, actor); err != nil {
		return false, err
	}
	if len(policyIDs) == 0 {
		return true, nil
	}
	var ranges []netip.Prefix
	for _, id := range policyIDs {
		p, err := s.one(ctx, s.db.R, orbitID, id)
		if err != nil {
			return false, err
		}
		for _, e := range p.Entries {
			if pf, err := ParseEntry(e.CIDR); err == nil {
				ranges = append(ranges, pf)
			}
		}
	}
	return Match(ranges, ip), nil
}

// --- enforcement ----------------------------------------------------------

// How a request names its app.
const (
	ByCode     = "code"     // the public link's code
	ByKey      = "key"      // a Service API key (mk-..., mf-... or mkb-...)
	ByHook     = "hook"     // a webhook token
	ByEndpoint = "endpoint" // a plugin endpoint token
)

// Target says which app a request is for.
type Target struct {
	By  string
	Ref string
}

func hashHex(s string) string {
	h := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%x", h[:16])
}

func (s *Service) fresh(gen uint64, exp time.Time) bool {
	return gen == s.gen.Load() && s.now().Before(exp)
}

// anyApplied is a cheap test that lets requests skip everything when no
// orbit uses IP policies at all.
func (s *Service) anyApplied(ctx context.Context) (bool, error) {
	s.mu.Lock()
	c := s.any
	s.mu.Unlock()
	if s.fresh(c.gen, c.exp) {
		return c.v, nil
	}
	gen := s.gen.Load()
	var n int
	err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM ip_policy_apps LIMIT 1) t`).Scan(&n)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	s.any = cached[bool]{v: n > 0, exp: s.now().Add(rulesTTL), gen: gen}
	s.mu.Unlock()
	return n > 0, nil
}

func (s *Service) appFor(ctx context.Context, t Target) (string, error) {
	var key, q string
	var args []any
	switch t.By {
	case ByCode:
		if t.Ref == "" || len(t.Ref) > 64 {
			return "", nil
		}
		key = "code:" + t.Ref
		q = `SELECT id FROM assistants WHERE public_code = ? UNION ALL SELECT id FROM flows WHERE public_code = ?`
		args = []any{t.Ref, t.Ref}
	case ByKey:
		h := sha256.Sum256([]byte(t.Ref))
		key = "key:" + hashHex(t.Ref)
		switch {
		case strings.HasPrefix(t.Ref, "mk-"):
			q = `SELECT assistant_id FROM api_keys WHERE key_hash = ?`
		case strings.HasPrefix(t.Ref, "mf-"):
			q = `SELECT flow_id FROM flow_api_keys WHERE key_hash = ?`
		case strings.HasPrefix(t.Ref, "mkb-"):
			q = `SELECT id FROM knowledge_keys WHERE key_hash = ?`
		default:
			return "", nil
		}
		args = []any{h[:]}
	case ByHook:
		h := sha256.Sum256([]byte(t.Ref))
		key = "hook:" + hashHex(t.Ref)
		q = `SELECT flow_id FROM flow_triggers WHERE token_hash = ? AND kind = 'webhook'`
		args = []any{h[:]}
	case ByEndpoint:
		h := sha256.Sum256([]byte(t.Ref))
		key = "endpoint:" + hashHex(t.Ref)
		q = `SELECT id FROM plugin_endpoints WHERE token_hash = ?`
		args = []any{h[:]}
	default:
		return "", nil
	}
	s.mu.Lock()
	c, ok := s.apps[key]
	s.mu.Unlock()
	if ok && s.now().Before(c.exp) {
		return c.v, nil
	}
	var id string
	err := s.db.R.QueryRowContext(ctx, q, args...).Scan(&id)
	ttl := appsTTL
	if errors.Is(err, sql.ErrNoRows) {
		id, err, ttl = "", nil, missTTL
	}
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	if len(s.apps) >= cacheMax {
		clear(s.apps)
	}
	s.apps[key] = cached[string]{v: id, exp: s.now().Add(ttl)}
	s.mu.Unlock()
	return id, nil
}

func (s *Service) rulesFor(ctx context.Context, appID, point string) (ruleset, error) {
	key := appID + "\x00" + point
	s.mu.Lock()
	c, ok := s.rules[key]
	s.mu.Unlock()
	if ok && s.fresh(c.gen, c.exp) {
		return c.v, nil
	}
	gen := s.gen.Load()
	rows, err := s.db.R.QueryContext(ctx, `SELECT p.entries_json FROM ip_policy_apps pa JOIN ip_policies p ON p.id = pa.policy_id
		WHERE pa.app_id = ? AND pa.access_point = ?`, appID, point)
	if err != nil {
		return ruleset{}, err
	}
	defer func() { _ = rows.Close() }()
	var rs ruleset
	for rows.Next() {
		var ej string
		if err := rows.Scan(&ej); err != nil {
			return ruleset{}, err
		}
		rs.guarded = true
		var es []Entry
		if err := json.Unmarshal([]byte(ej), &es); err != nil {
			continue // a damaged policy allows nothing
		}
		for _, e := range es {
			if p, err := ParseEntry(e.CIDR); err == nil {
				rs.ranges = append(rs.ranges, p)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return ruleset{}, err
	}
	s.mu.Lock()
	if len(s.rules) >= cacheMax {
		clear(s.rules)
	}
	s.rules[key] = cached[ruleset]{v: rs, exp: s.now().Add(rulesTTL), gen: gen}
	s.mu.Unlock()
	return rs, nil
}

// Allowed decides a request to an access point. A target that names no app
// (an unknown key or code) is allowed here: the endpoint refuses it itself.
// An access point without policies is open. A database error is returned so
// the caller can refuse: an allowlist must not open when it cannot be read.
func (s *Service) Allowed(ctx context.Context, t Target, point string, ip netip.Addr, ipKnown bool) (bool, error) {
	applied, err := s.anyApplied(ctx)
	if err != nil {
		return false, err
	}
	if !applied {
		return true, nil
	}
	appID, err := s.appFor(ctx, t)
	if err != nil {
		return false, err
	}
	if appID == "" {
		return true, nil
	}
	rs, err := s.rulesFor(ctx, appID, point)
	if err != nil {
		return false, err
	}
	if !rs.guarded {
		return true, nil
	}
	if !ipKnown {
		return false, nil
	}
	return Match(rs.ranges, ip), nil
}
