// Package flow runs flows: graphs of nodes that call models, search
// knowledge, run code and call services. docs/engine.md describes the format
// and the rules.
package flow

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mercury/internal/apptag"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"mercury/internal/blob"
	"mercury/internal/identity"
	"mercury/internal/llm"
	"mercury/internal/moderation"
	"mercury/internal/secrets"
	"mercury/internal/store"
)

// Roles answers "what is this account's role in this orbit".
type Roles interface {
	Role(ctx context.Context, orbitID, accountID string) (string, error)
}

var rank = map[string]int{identity.RoleViewer: 1, identity.RoleEditor: 2, identity.RoleAdmin: 3, identity.RoleOwner: 4}

// Errors with their own meaning for the API.
var (
	ErrNotPublished = errors.New("the flow has no published version")
	ErrBusy         = errors.New("too many flows are running; try again shortly")
)

// ConflictError means the draft changed since the editor loaded it.
type ConflictError struct{ Revision int }

func (e *ConflictError) Error() string {
	return fmt.Sprintf("the flow was saved by someone else (revision %d)", e.Revision)
}

// InvalidError means the graph has errors that stop it from running.
type InvalidError struct{ Issues []Issue }

func (e *InvalidError) Error() string { return "the flow has errors" }

// Flow is a flow as the console sees it.
type Flow struct {
	ID          string       `json:"id"`
	OrbitID     string       `json:"orbit_id"`
	Kind        string       `json:"kind"`
	Name        string       `json:"name"`
	Description string       `json:"description"`
	Revision    int          `json:"revision"`
	Graph       *Graph       `json:"graph,omitempty"`
	Issues      []Issue      `json:"issues,omitempty"`
	Nodes       int          `json:"nodes"`
	Live        *VersionInfo `json:"live,omitempty"`
	Changed     bool         `json:"changed"`
	Public      PublicLink   `json:"public"`
	CreatedAt   time.Time    `json:"created_at"`
	UpdatedAt   time.Time    `json:"updated_at"`
	UpdatedBy   string       `json:"updated_by"`
	// CreatedBy is the account that made the flow; empty for a flow whose maker is unknown.
	CreatedBy string `json:"created_by"`
	// TagIDs are the ids of the orbit's tags the flow carries.
	TagIDs []string `json:"tag_ids"`
}

// VersionInfo summarises a published version.
type VersionInfo struct {
	ID          string    `json:"id"`
	Number      int       `json:"number"`
	Notes       string    `json:"notes,omitempty"`
	PublishedAt time.Time `json:"published_at"`
	PublishedBy string    `json:"published_by,omitempty"`
}

// Service stores flows and runs them.
type Service struct {
	db    *store.DB
	keys  *secrets.Keyring // nil: secret variables are refused
	guard moderation.Guard // nil: no content moderation
	roles Roles
	svc   Services
	// origin marks the context of runs that go on without their request.
	origin Origin
	log    *slog.Logger
	now    func() time.Time

	sem    chan struct{}
	mu     sync.Mutex
	active map[string]*activeRun
	// renewing tells whether renewLeases runs; leaseEvery is how often.
	renewing   bool
	leaseEvery time.Duration

	notifier  Notifier
	publicURL string
	// blobs holds the full outputs of big steps; nil keeps previews only.
	blobs    blob.Store
	waitTick time.Duration
	onFinish []func(RunEnd)
	// bg tracks resumed runs and notifications in the background.
	bg sync.WaitGroup

	// Active counts runs in progress (exported as a metric).
	Active atomic.Int64
}

type activeRun struct {
	orbitID string
	flowID  string
	endUser string
	// cancel stops the run with errStopRequested as the cause.
	cancel func()
}

// A running run holds a lease in the database, renewed while it runs. A run
// whose lease ran out lost its process (a restart, a crash) and is marked
// interrupted; one still leased may run in another process on the same
// database.
const (
	runLease      = 2 * time.Minute
	runLeaseRenew = 30 * time.Second
)

// errStopRequested is the cause of a run's context when someone stopped it.
var errStopRequested = errors.New("the run was stopped")

// register makes a run stoppable. A run that waits for a person and is
// resumed again may be registered anew before the last part deregisters, so
// deregister removes only its own entry.
func (s *Service) register(runID string, a *activeRun) {
	s.mu.Lock()
	s.active[runID] = a
	if !s.renewing {
		s.renewing = true
		go s.renewLeases()
	}
	s.mu.Unlock()
}

func (s *Service) deregister(runID string, a *activeRun) {
	s.mu.Lock()
	if s.active[runID] == a {
		delete(s.active, runID)
	}
	s.mu.Unlock()
}

// Options tune the service.
type Options struct {
	Log *slog.Logger
	Now func() time.Time
	// MaxRuns bounds runs in progress across all orbits. A run that waits
	// for a person does not count.
	MaxRuns int
	// Notifier tells people that a run waits for them; nil sends nothing.
	Notifier Notifier
	// PublicURL is the server's address for the links in waits ("/w/<token>"
	// is added to it).
	PublicURL string
	// WaitTick is how often waits are checked for timeouts and for answers
	// not yet fed into their run (5 s by default).
	WaitTick time.Duration
	// Blobs is where step outputs over 64 KB are kept, under <run>/. Nil
	// uses OutputsDir.
	Blobs blob.Store
	// OutputsDir is the local directory used when Blobs is nil. Both empty
	// keeps only a preview in the trace.
	OutputsDir string
	// Keys encrypts secret environment variables; nil refuses them.
	Keys *secrets.Keyring
	// Moderator checks the questions and answers of apps that switched
	// content moderation on; nil turns it off.
	Moderator moderation.Guard
	// Origin carries what a request's context says about who asked across a
	// pause: a run that goes on in the background (an answered wait, a worker)
	// has no request, so the mark is stored with the run and put back. Nil
	// records and restores nothing.
	Origin Origin
}

// Origin is how the host marks the context of a request that came from a
// signed-in person in the console (the mark lets debug plugins run for them
// and for no one else). The flow package knows nothing of plugins: it keeps
// the string Of returns with the run and gives it back to Restore whenever
// the run goes on without its request.
type Origin struct {
	// Of returns the origin of a request's context: "console", or "" for any
	// other (a public page, the API, MCP, a webhook, a trigger).
	Of func(ctx context.Context) string
	// Restore marks ctx as coming from that origin again; "" returns ctx as is.
	Restore func(ctx context.Context, origin string) context.Context
}

func (o Origin) of(ctx context.Context) string {
	if o.Of == nil {
		return ""
	}
	return o.Of(ctx)
}

func (o Origin) restore(ctx context.Context, origin string) context.Context {
	if o.Restore == nil || origin == "" {
		return ctx
	}
	return o.Restore(ctx, origin)
}

// New creates the service and marks runs whose lease ran out as
// interrupted. Runs that wait for a person are kept: they live in the
// database, not in memory.
func New(db *store.DB, roles Roles, svc Services, o Options) *Service {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.MaxRuns <= 0 {
		o.MaxRuns = 32
	}
	if o.WaitTick <= 0 {
		o.WaitTick = 5 * time.Second
	}
	s := &Service{db: db, keys: o.Keys, guard: o.Moderator, roles: roles, svc: svc, log: o.Log, now: o.Now,
		sem: make(chan struct{}, o.MaxRuns), active: map[string]*activeRun{}, leaseEvery: runLeaseRenew,
		notifier: o.Notifier, publicURL: strings.TrimRight(o.PublicURL, "/"), waitTick: o.WaitTick, blobs: o.Blobs, origin: o.Origin}
	if s.blobs == nil && o.OutputsDir != "" {
		s.blobs = blob.NewFS(o.OutputsDir)
	}
	s.interruptLost(context.Background())
	return s
}

// interruptLost marks running runs whose lease ran out as interrupted. A run
// cut off while it went on after an answer may have other waits open: they
// close with it. OnFinish hears about each run. Runs of this process are
// skipped: their lease is renewed while they run.
func (s *Service) interruptLost(ctx context.Context) {
	now := s.now().UnixMilli()
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, orbit_id, flow_id, source, COALESCE(end_user, '') FROM flow_runs
		WHERE status = 'running' AND (lease_until IS NULL OR lease_until < ?) LIMIT 200`, now)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("flows: finding interrupted runs", "err", err)
		}
		return
	}
	var lost []*runMeta
	for rows.Next() {
		m := &runMeta{}
		if rows.Scan(&m.runID, &m.orbitID, &m.flowID, &m.source, &m.endUser) == nil {
			lost = append(lost, m)
		}
	}
	_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
	const msg = "the server stopped during the run"
	for _, m := range lost {
		s.mu.Lock()
		_, own := s.active[m.runID]
		s.mu.Unlock()
		if own {
			continue
		}
		done := false
		err := s.db.Tx(ctx, func(tx *sql.Tx) error {
			done = false // the transaction may run again
			// Compared again: the owner may have renewed the lease meanwhile.
			r, err := tx.ExecContext(ctx, `UPDATE flow_runs SET status = 'interrupted', error = ?, finished_at = ?, lease_until = NULL
				WHERE id = ? AND status = 'running' AND (lease_until IS NULL OR lease_until < ?)`, msg, now, m.runID, now)
			if err != nil {
				return err
			}
			if n, _ := r.RowsAffected(); n == 0 {
				return nil
			}
			if _, err := tx.ExecContext(ctx, `UPDATE flow_waits SET status = 'cancelled' WHERE run_id = ? AND status = 'waiting'`, m.runID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE node_runs SET status = 'stopped' WHERE run_id = ? AND status = 'waiting'`, m.runID); err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `DELETE FROM flow_run_state WHERE run_id = ?`, m.runID)
			done = err == nil
			return err
		})
		if err != nil {
			if ctx.Err() == nil {
				s.log.Warn("flows: marking an interrupted run", "run", m.runID, "err", err)
			}
			return
		}
		if done {
			s.ended(m, &RunResult{RunID: m.runID, Status: "interrupted", Error: msg, Outputs: map[string]any{}})
		}
	}
}

// renewLeases checks for remote stops and keeps the run leases fresh.
// The loop exits after the last locally owned run finishes.
func (s *Service) renewLeases() {
	renew := time.NewTicker(s.leaseEvery)
	defer renew.Stop()
	stops := time.NewTicker(time.Second)
	defer stops.Stop()
	for {
		leases := false
		select {
		case <-renew.C:
			leases = true
		case <-stops.C:
		}
		s.mu.Lock()
		if len(s.active) == 0 {
			s.renewing = false
			s.mu.Unlock()
			return
		}
		ids := make([]any, 0, len(s.active))
		for id := range s.active {
			ids = append(ids, id)
		}
		s.mu.Unlock()

		if leases {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			args := append([]any{s.now().Add(runLease).UnixMilli()}, ids...)
			_, err := s.db.W.ExecContext(ctx, `UPDATE flow_runs SET lease_until = ? WHERE status = 'running' AND id IN (?`+ //nolint:gosec // only placeholders are concatenated
				strings.Repeat(", ?", len(ids)-1)+`)`, args...)
			cancel()
			if err != nil {
				s.log.Warn("flows: renewing run leases", "err", err)
			}
		} else if err := s.pollRunStops(ids); err != nil {
			s.log.Warn("flows: reading stop requests", "err", err)
		}
	}
}

func (s *Service) pollRunStops(ids []any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	rows, err := s.db.R.QueryContext(ctx, `SELECT id FROM flow_runs WHERE status = 'running' AND stop_requested = 1 AND id IN (?`+ //nolint:gosec // only placeholders are concatenated
		strings.Repeat(", ?", len(ids)-1)+`)`, ids...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		s.mu.Lock()
		if a := s.active[id]; a != nil {
			a.cancel()
		}
		s.mu.Unlock()
	}
	return rows.Err()
}

// OnFinish registers fn to hear about runs that went on after waiting for a
// person: each later part of such a run ends with fn (finished, failed,
// stopped, or waiting again). The first part's result goes to whoever
// started the run, as always. fn also hears about runs marked interrupted
// because the process running them was gone.
func (s *Service) OnFinish(fn func(RunEnd)) {
	s.mu.Lock()
	s.onFinish = append(s.onFinish, fn)
	s.mu.Unlock()
}

func (s *Service) ended(m *runMeta, res *RunResult) {
	s.mu.Lock()
	fns := append([]func(RunEnd){}, s.onFinish...)
	s.mu.Unlock()
	for _, fn := range fns {
		fn(RunEnd{OrbitID: m.orbitID, FlowID: m.flowID, Source: m.source, EndUser: m.endUser, Result: res})
	}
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

func cleanName(v string) (string, error) {
	v = strings.TrimSpace(v)
	switch n := utf8.RuneCountInString(v); {
	case n == 0:
		return "", validation("name", "required", "required")
	case n > 80:
		return "", validation("name", "too_long", "at most 80 characters")
	}
	return v, nil
}

const flowColumns = `f.id, f.orbit_id, f.kind, f.name, f.description, f.graph_json, f.revision, f.created_at, f.updated_at, f.updated_by,
	COALESCE(f.public_code, ''), f.public_enabled,
	v.id, v.number, v.notes, v.published_at, v.published_by, v.graph_json, f.created_by
	FROM flows f LEFT JOIN flow_versions v ON v.id = f.live_version_id`

type scanner interface{ Scan(...any) error }

func scanFlow(r scanner, withGraph bool) (*Flow, error) {
	f := Flow{TagIDs: []string{}}
	var graph string
	var created, updated int64
	var vID, vNotes, vBy, vGraph sql.NullString
	var vNum, vAt sql.NullInt64
	if err := r.Scan(&f.ID, &f.OrbitID, &f.Kind, &f.Name, &f.Description, &graph, &f.Revision, &created, &updated, &f.UpdatedBy,
		&f.Public.Code, &f.Public.Enabled, &vID, &vNum, &vNotes, &vAt, &vBy, &vGraph, &f.CreatedBy); err != nil {
		return nil, err
	}
	f.CreatedAt, f.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
	g, err := ParseGraph([]byte(graph))
	if err != nil {
		return nil, err
	}
	f.Nodes = len(g.Nodes)
	if withGraph {
		f.Graph = g
		f.Issues = Check(g, f.Kind)
		if f.Issues == nil {
			f.Issues = []Issue{}
		}
	}
	if vID.Valid {
		f.Live = &VersionInfo{ID: vID.String, Number: int(vNum.Int64), Notes: vNotes.String, PublishedAt: time.UnixMilli(vAt.Int64), PublishedBy: vBy.String}
		f.Changed = !sameGraph(graph, vGraph.String)
	} else {
		f.Changed = true
	}
	return &f, nil
}

// sameGraph compares graphs by what runs: positions and notes do not count.
func sameGraph(a, b string) bool {
	ga, err1 := ParseGraph([]byte(a))
	gb, err2 := ParseGraph([]byte(b))
	if err1 != nil || err2 != nil {
		return a == b
	}
	return runShape(ga) == runShape(gb)
}

func runShape(g *Graph) string {
	type n struct {
		ID, Type, Title, Parent string
		Data                    json.RawMessage
		OnError                 *ErrorPolicy
		Retry                   *Retry
	}
	nodes := make([]n, len(g.Nodes))
	for i, x := range g.Nodes {
		nodes[i] = n{x.ID, x.Type, x.Title, x.Parent, x.Data, x.OnError, x.Retry}
	}
	b, _ := json.Marshal(struct {
		N []n
		E []Edge
		V []EnvVar
	}{nodes, g.Edges, g.Env})
	return string(b)
}

// List returns an orbit's flows, most recently changed first.
func (s *Service) List(ctx context.Context, orbitID, actor string) ([]Flow, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+flowColumns+` WHERE f.orbit_id = ? ORDER BY f.updated_at DESC LIMIT 500`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Flow{}
	for rows.Next() {
		f, err := scanFlow(rows, false)
		if err != nil {
			return nil, err
		}
		out = append(out, *f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()
	tags, err := apptag.IDs(ctx, s.db.R, orbitID, apptag.Flow)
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

// Get returns a flow with its draft graph and the graph's issues.
func (s *Service) Get(ctx context.Context, orbitID, actor, id string) (*Flow, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	return s.pub(ctx, orbitID, id)
}

// pub is get for callers outside the service: secrets are masked.
func (s *Service) pub(ctx context.Context, orbitID, id string) (*Flow, error) {
	f, err := s.get(ctx, orbitID, id)
	if err != nil {
		return nil, err
	}
	if f.TagIDs, err = apptag.IDsOf(ctx, s.db.R, apptag.Flow, f.ID); err != nil {
		return nil, err
	}
	return masked(f), nil
}

// masked returns a copy of f whose graph is safe to send to a browser.
func masked(f *Flow) *Flow {
	c := *f
	c.Graph = f.Graph.Masked()
	return &c
}

func (s *Service) get(ctx context.Context, orbitID, id string) (*Flow, error) {
	f, err := scanFlow(s.db.R.QueryRowContext(ctx, `SELECT `+flowColumns+` WHERE f.id = ? AND f.orbit_id = ?`, id, orbitID), true)
	return f, notFound(err)
}

// CreateInput starts a flow.
type CreateInput struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Description string `json:"description"`
	// CredentialID and Model, when set, fill the starter LLM node.
	CredentialID string `json:"credential_id"`
	Model        string `json:"model"`
	// Locale ("ru" or "en") picks the language of the starter steps' titles.
	Locale string `json:"locale"`
}

// Create makes a flow with a starter graph.
func (s *Service) Create(ctx context.Context, orbitID, actor string, in CreateInput) (*Flow, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	name, err := cleanName(in.Name)
	if err != nil {
		return nil, err
	}
	if in.Kind != "flow" && in.Kind != "chat" {
		return nil, validation("kind", "invalid", "kind is flow or chat")
	}
	desc := strings.TrimSpace(in.Description)
	if utf8.RuneCountInString(desc) > 500 {
		return nil, validation("description", "too_long", "at most 500 characters")
	}
	raw, _ := json.Marshal(starter(in))
	id, now := newID(), s.now().UnixMilli()
	_, err = s.db.W.ExecContext(ctx, `INSERT INTO flows(id, orbit_id, kind, name, description, graph_json, revision, created_by, created_at, updated_by, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?)`, id, orbitID, in.Kind, name, desc, string(raw), actor, now, actor, now)
	if err != nil {
		return nil, err
	}
	return s.pub(ctx, orbitID, id)
}

func starter(in CreateInput) *Graph {
	data := func(v any) json.RawMessage {
		b, _ := json.Marshal(v)
		return b
	}
	tr := func(en, ru string) string {
		if strings.HasPrefix(in.Locale, "ru") {
			return ru
		}
		return en
	}
	if in.Kind == "chat" {
		return &Graph{
			Nodes: []Node{
				{ID: "start", Type: "start", Title: tr("Start", "Начало"), Position: Point{0, 80}, Data: data(startNode{Inputs: []InputField{}})},
				{ID: "llm", Type: "llm", Title: tr("Model", "Модель"), Position: Point{320, 80}, Data: data(llmNode{
					CredentialID: in.CredentialID, Model: in.Model, Prompt: "{{sys.query}}", Memory: true, Output: "text", Fields: []Field{}})},
				{ID: "answer", Type: "answer", Title: tr("Answer", "Ответ"), Position: Point{640, 80}, Data: data(answerNode{Text: "{{llm.text}}"})},
			},
			Edges: []Edge{{ID: "e1", Source: "start", Target: "llm"}, {ID: "e2", Source: "llm", Target: "answer"}},
			Notes: []Note{},
		}
	}
	return &Graph{
		Nodes: []Node{
			{ID: "start", Type: "start", Title: tr("Start", "Начало"), Position: Point{0, 80}, Data: data(startNode{Inputs: []InputField{
				{Name: "text", Label: tr("Text", "Текст"), Type: "paragraph", Required: true}}})},
			{ID: "end", Type: "end", Title: tr("End", "Результат"), Position: Point{320, 80}, Data: data(endNode{Outputs: []NamedValue{{Name: "result", Value: "{{start.text}}"}}})},
		},
		Edges: []Edge{{ID: "e1", Source: "start", Target: "end"}},
		Notes: []Note{},
	}
}

// SaveInput is an edit of a flow's draft.
type SaveInput struct {
	Graph       json.RawMessage `json:"graph,omitempty"`
	Revision    int             `json:"revision"`
	Name        *string         `json:"name,omitempty"`
	Description *string         `json:"description,omitempty"`
	// AdoptEnv lets the graph's own environment replace the draft's: set by
	// an import (a blueprint, a template), whose secrets arrive empty. A
	// plain save never changes the environment (see SetEnv).
	AdoptEnv bool `json:"-"`
}

// Save stores the draft if nobody saved since revision in.Revision.
func (s *Service) Save(ctx context.Context, orbitID, actor, id string, in SaveInput) (*Flow, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	cur, err := s.get(ctx, orbitID, id)
	if err != nil {
		return nil, err
	}
	name, desc := cur.Name, cur.Description
	if in.Name != nil {
		if name, err = cleanName(*in.Name); err != nil {
			return nil, err
		}
	}
	if in.Description != nil {
		desc = strings.TrimSpace(*in.Description)
		if utf8.RuneCountInString(desc) > 500 {
			return nil, validation("description", "too_long", "at most 500 characters")
		}
	}
	graph := ""
	// JSON null means the same as an omitted graph: keep the draft.
	if t := bytes.TrimSpace(in.Graph); len(t) > 0 && !bytes.Equal(t, []byte("null")) {
		var probe map[string]json.RawMessage
		if json.Unmarshal(t, &probe) == nil {
			nodes, ok := probe["nodes"]
			if !ok {
				return nil, validation("graph.nodes", "required", "the graph needs a nodes list")
			}
			if bytes.Equal(bytes.TrimSpace(nodes), []byte("null")) {
				return nil, validation("graph.nodes", "invalid", "nodes must be a list, not null")
			}
		}
		g, err := ParseGraph(t)
		if err != nil {
			return nil, validation("graph", "invalid", err.Error())
		}
		if in.AdoptEnv && len(g.Env) > 0 {
			if g.Env, err = s.sealEnv(ctx, orbitID, id, g.Env, cur.Graph.Env); err != nil {
				return nil, err
			}
		} else {
			g.Env = cloneEnv(cur.Graph.Env)
		}
		b, _ := json.Marshal(g)
		graph = string(b)
	}
	res, err := s.db.W.ExecContext(ctx, `UPDATE flows SET name = ?, description = ?,
		graph_json = CASE WHEN ? = '' THEN graph_json ELSE ? END,
		revision = revision + 1, updated_by = ?, updated_at = ?
		WHERE id = ? AND orbit_id = ? AND revision = ?`,
		name, desc, graph, graph, actor, s.now().UnixMilli(), id, orbitID, in.Revision)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		latest, err := s.get(ctx, orbitID, id)
		if err != nil {
			return nil, err
		}
		return nil, &ConflictError{Revision: latest.Revision}
	}
	return s.pub(ctx, orbitID, id)
}

// Delete removes a flow with its versions and runs.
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
	var runIDs []string
	if s.blobs != nil {
		if rows, err := s.db.R.QueryContext(ctx, `SELECT id FROM flow_runs WHERE flow_id = ? AND orbit_id = ?`, id, orbitID); err == nil {
			for rows.Next() {
				var rid string
				if rows.Scan(&rid) == nil {
					runIDs = append(runIDs, rid)
				}
			}
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
		}
	}
	res, err := s.db.W.ExecContext(ctx, `DELETE FROM flows WHERE id = ? AND orbit_id = ?`, id, orbitID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return identity.ErrNotFound
	}
	s.removeRunOutputs(runIDs)
	return nil
}

// Publish freezes the draft into a new live version.
func (s *Service) Publish(ctx context.Context, orbitID, actor, id, notes string) (*Flow, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	f, err := s.get(ctx, orbitID, id)
	if err != nil {
		return nil, err
	}
	if HasErrors(f.Issues) {
		return nil, &InvalidError{Issues: f.Issues}
	}
	notes = strings.TrimSpace(notes)
	if utf8.RuneCountInString(notes) > 500 {
		return nil, validation("notes", "too_long", "at most 500 characters")
	}
	raw, _ := json.Marshal(f.Graph)
	if f.Live != nil && !f.Changed {
		// Same run shape; layout counts too, so only a draft whose stored JSON
		// equals the live version's has nothing new to publish.
		var liveJSON string
		if err := s.db.R.QueryRowContext(ctx, `SELECT graph_json FROM flow_versions WHERE id = ?`, f.Live.ID).Scan(&liveJSON); err == nil && sameStored(string(raw), liveJSON) {
			return masked(f), nil
		}
	}
	vid, now := newID(), s.now().UnixMilli()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var num int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(number), 0) + 1 FROM flow_versions WHERE flow_id = ?`, id).Scan(&num); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO flow_versions(id, flow_id, number, graph_json, notes, published_by, published_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, vid, id, num, string(raw), notes, actor, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE flows SET live_version_id = ? WHERE id = ?`, vid, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.pub(ctx, orbitID, id)
}

// Versions lists published versions, newest first.
func (s *Service) Versions(ctx context.Context, orbitID, actor, id string) ([]VersionInfo, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if _, err := s.get(ctx, orbitID, id); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, number, notes, published_at, published_by FROM flow_versions
		WHERE flow_id = ? ORDER BY number DESC LIMIT 200`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []VersionInfo{}
	for rows.Next() {
		var v VersionInfo
		var at int64
		if err := rows.Scan(&v.ID, &v.Number, &v.Notes, &at, &v.PublishedBy); err != nil {
			return nil, err
		}
		v.PublishedAt = time.UnixMilli(at)
		out = append(out, v)
	}
	return out, rows.Err()
}

// Restore copies a published version back into the draft.
func (s *Service) Restore(ctx context.Context, orbitID, actor, id, versionID string) (*Flow, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	res, err := s.db.W.ExecContext(ctx, `UPDATE flows SET graph_json = (SELECT graph_json FROM flow_versions WHERE id = ? AND flow_id = ?),
		revision = revision + 1, updated_by = ?, updated_at = ?
		WHERE id = ? AND orbit_id = ? AND EXISTS (SELECT 1 FROM flow_versions WHERE id = ? AND flow_id = ?)`,
		versionID, id, actor, s.now().UnixMilli(), id, orbitID, versionID, id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, identity.ErrNotFound
	}
	return s.pub(ctx, orbitID, id)
}

// ---- runs ----

// RunInput starts a run.
type RunInput struct {
	Inputs         map[string]any `json:"inputs"`
	Query          string         `json:"query"`
	ConversationID string         `json:"conversation_id"`
	// Live runs the published version instead of the draft.
	Live bool `json:"live"`
	// Source and EndUser are set by the caller, not the client.
	Source  string `json:"-"`
	EndUser string `json:"-"`
	Limits  Limits `json:"-"`
}

// RunResult is a finished run.
type RunResult struct {
	RunID          string         `json:"run_id"`
	ConversationID string         `json:"conversation_id,omitempty"`
	Status         string         `json:"status"`
	Outputs        map[string]any `json:"outputs"`
	Answer         string         `json:"answer,omitempty"`
	Error          string         `json:"error,omitempty"`
	ErrorCode      string         `json:"error_code,omitempty"`
	ErrorNode      string         `json:"error_node,omitempty"`
	Usage          llm.Usage      `json:"usage"`
	Cost           *float64       `json:"cost,omitempty"`
	Steps          int            `json:"steps"`
	ElapsedMS      int64          `json:"elapsed_ms"`
	// Waits are the steps that wait for a person when Status is "waiting".
	Waits []WaitInfo `json:"waits,omitempty"`
}

// RunEnd is a later part of a run that waited for a person, for OnFinish.
type RunEnd struct {
	OrbitID, FlowID, Source, EndUser string
	Result                           *RunResult
}

// runMeta is what a run keeps across its parts: before a pause and after
// each resume.
type runMeta struct {
	runID, orbitID, flowID, flowName, kind string
	versionID                              string // "" for a run of the draft
	graphJSON                              string // the draft graph, kept with a paused draft run
	source, endUser, convID                string
	origin                                 string // "console" when a signed-in person started the run; see Origin
	limits                                 Limits
	activeMS                               int64  // time spent running before this part
	hadWaits                               bool   // waits were stored for this run before this part
	modNote                                string // what content moderation noted about the question (a checker failure)
}

// Run runs a flow from the console. onStart is called once the run is
// recorded; onEvent gets node and answer events as they happen.
func (s *Service) Run(ctx context.Context, orbitID, actor, id string, in RunInput,
	onStart func(runID, conversationID string) error, onEvent func(Event)) (*RunResult, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	in.Source = "console"
	return s.run(ctx, orbitID, actor, id, in, onStart, onEvent)
}

// RunAsApp runs a flow's live version for the Service API or a public page.
// endUser names who is asking ("api:<user>", "v:<visitor>").
func (s *Service) RunAsApp(ctx context.Context, orbitID, id, source, endUser string, in RunInput,
	onStart func(runID, conversationID string) error, onEvent func(Event)) (*RunResult, error) {
	in.Live, in.Source, in.EndUser = true, source, endUser
	return s.run(ctx, orbitID, "", id, in, onStart, onEvent)
}

func (s *Service) run(ctx context.Context, orbitID, actor, id string, in RunInput,
	onStart func(runID, conversationID string) error, onEvent func(Event)) (*RunResult, error) {
	f, err := s.get(ctx, orbitID, id)
	if err != nil {
		return nil, err
	}
	g := f.Graph
	var versionID any
	if in.Live {
		if f.Live == nil {
			return nil, ErrNotPublished
		}
		var raw string
		if err := s.db.R.QueryRowContext(ctx, `SELECT graph_json FROM flow_versions WHERE id = ?`, f.Live.ID).Scan(&raw); err != nil {
			return nil, err
		}
		if g, err = ParseGraph([]byte(raw)); err != nil {
			return nil, err
		}
		versionID = f.Live.ID
	}
	cg, issues := compile(g, f.Kind)
	if cg == nil {
		return nil, &InvalidError{Issues: issues}
	}
	env, secretVals, err := s.openEnv(ctx, orbitID, id, g.Env)
	if err != nil {
		return nil, validation("env", "unreadable", err.Error())
	}
	start := cg.start.spec.(*startNode)
	inputs, err := start.cleanInputs(in.Inputs)
	if err != nil {
		var ie *InputError
		if errors.As(err, &ie) {
			return nil, validation("inputs."+ie.Field, ie.Reason, err.Error())
		}
		return nil, err
	}
	query := strings.TrimSpace(in.Query)
	if f.Kind == "chat" {
		switch n := utf8.RuneCountInString(query); {
		case n == 0:
			return nil, validation("query", "required", "required")
		case n > 20000:
			return nil, validation("query", "too_long", "at most 20000 characters")
		}
	}
	limits := in.Limits
	if limits.MaxSteps <= 0 {
		limits.MaxSteps = DefaultLimits.MaxSteps
	}
	if limits.Timeout <= 0 {
		limits.Timeout = DefaultLimits.Timeout
	}
	if limits.Parallel <= 0 {
		limits.Parallel = DefaultLimits.Parallel
	}

	select {
	case s.sem <- struct{}{}:
	default:
		return nil, ErrBusy
	}
	defer func() { <-s.sem }()

	// Conversation and memory for chat flows.
	var history []llm.Message
	convID := ""
	newConv := false
	dialogue := 1
	if f.Kind == "chat" {
		if in.ConversationID != "" {
			if err := s.ownConversation(ctx, id, actor, in.EndUser, in.ConversationID); err != nil {
				return nil, err
			}
			convID = in.ConversationID
			if history, err = s.history(ctx, convID); err != nil {
				return nil, err
			}
			var done int
			if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM flow_runs WHERE conversation_id = ?`, convID).Scan(&done); err == nil {
				dialogue = done + 1
			}
		} else {
			convID, newConv = newID(), true
		}
	}

	runID, started := newID(), s.now()
	inJSON, _ := json.Marshal(clip(inputs, 64<<10))
	var account, endUser, conv any
	if actor != "" {
		account = actor
	}
	if in.EndUser != "" {
		endUser = in.EndUser
	}
	if convID != "" {
		conv = convID
	}
	origin := s.origin.of(ctx)
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if newConv {
			title := strings.Join(strings.Fields(query), " ")
			if utf8.RuneCountInString(title) > 60 {
				title = string([]rune(title)[:60])
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO flow_conversations(id, flow_id, account_id, end_user, source, title, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, convID, id, account, endUser, in.Source, title, started.UnixMilli(), started.UnixMilli()); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO flow_runs(id, flow_id, orbit_id, version_id, conversation_id, source, origin, account_id, end_user, status, query, inputs_json, created_at, lease_until)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'running', ?, ?, ?, ?)`, runID, id, orbitID, versionID, conv, in.Source, origin, account, endUser, query, string(inJSON), started.UnixMilli(),
			started.Add(runLease).UnixMilli())
		return err
	})
	if err != nil {
		return nil, err
	}
	if onStart != nil {
		if err := onStart(runID, convID); err != nil {
			s.finish(runID, &RunResult{RunID: runID, Status: "stopped", Error: "the client went away"})
			return nil, err
		}
	}

	user := actor
	if in.EndUser != "" {
		user = in.EndUser
	}
	m := &runMeta{runID: runID, orbitID: orbitID, flowID: id, flowName: f.Name, kind: f.Kind, source: in.Source, origin: origin,
		endUser: in.EndUser, convID: convID, limits: limits}
	if versionID != nil {
		m.versionID = versionID.(string)
	} else {
		raw, _ := json.Marshal(g)
		m.graphJSON = string(raw)
	}
	rs := &runState{id: runID, flowID: id, orbitID: orbitID, source: in.Source, g: cg, svc: s.svc, limits: limits,
		history: history, streamed: map[string]bool{}, now: s.now, red: newRedactor(secretVals)}
	root := newScope(nil)
	root.set("sys", sysInput{runID: runID, flowID: id, source: in.Source, user: user, query: query, convID: convID,
		appVersion: versionLabel(f.Live, in.Live), started: started, dialogue: dialogue}.values())
	root.set("env", env)
	root.set(cg.start.ID, inputs)

	// Content moderation of the question: a flagged one never starts the graph.
	if s.guard != nil {
		if modIn, _ := s.guard.Active(ctx, orbitID, id); modIn {
			v := s.guard.Check(ctx, orbitID, id, moderation.PointInput, moderationInput(f.Kind, query, inputs))
			if v.Flagged {
				res := s.moderatedInput(m, rs, v, onEvent)
				if convID != "" {
					_, _ = s.db.W.ExecContext(context.WithoutCancel(ctx), `UPDATE flow_conversations SET updated_at = ? WHERE id = ?`, s.now().UnixMilli(), convID)
				}
				return res, nil
			}
			m.modNote = labelled(moderation.PointInput, v)
		}
	}

	res := s.execute(ctx, m, rs, root, rs.newSched("", nil), nil, onEvent)
	if convID != "" {
		_, _ = s.db.W.ExecContext(context.WithoutCancel(ctx), `UPDATE flow_conversations SET updated_at = ? WHERE id = ?`, s.now().UnixMilli(), convID)
	}
	return res, nil
}

// execute runs one part of a run: from its start, or from where it paused
// with the answers in feed. The part ends with the run finished, or paused
// again when human steps wait for a person.
func (s *Service) execute(ctx context.Context, m *runMeta, rs *runState, root *scope, sch *sched, feed []*answered,
	onEvent func(Event)) *RunResult {
	// Every part, the first or one after a pause, runs with the mark of the run's
	// origin: a part started from the database has no request to carry it.
	ctx = s.origin.restore(ctx, m.origin)
	partStart := s.now()
	s.Active.Add(1)
	defer s.Active.Add(-1)
	// Time spent waiting for a person does not count against the run's limit.
	budget := m.limits.Timeout - time.Duration(m.activeMS)*time.Millisecond
	if budget <= 0 {
		budget = time.Millisecond
	}
	runCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	stopCtx, stop := context.WithCancelCause(runCtx)
	defer stop(nil)
	entry := &activeRun{orbitID: m.orbitID, flowID: m.flowID, endUser: m.endUser, cancel: func() { stop(errStopRequested) }}
	s.register(m.runID, entry)
	defer s.deregister(m.runID, entry)

	// With output moderation on, the answer is held until it has been checked.
	modOut := false
	if s.guard != nil {
		_, modOut = s.guard.Active(ctx, m.orbitID, m.flowID)
		rs.hold = modOut
	}

	rec := &recorder{s: s, runID: m.runID}
	rs.emit = func(e Event) {
		if e.Type == "node" {
			rec.node(e.Node)
		}
		if onEvent != nil {
			onEvent(e)
		}
	}

	var runErr error
	for _, a := range feed {
		if runErr = rs.inject(sch, root, a); runErr != nil {
			break
		}
	}
	for runErr == nil {
		if runErr = rs.drive(stopCtx, sch, root); runErr != nil {
			break
		}
		// Answers to earlier waits that came while this part ran go in now.
		if len(sch.waits) <= sch.fresh || !m.hadWaits {
			break
		}
		late, err := s.claimAnswers(context.WithoutCancel(ctx), m.runID)
		if err != nil {
			s.log.Warn("flows: reading answers", "run", m.runID, "err", err)
		}
		if len(late) == 0 {
			break
		}
		for _, a := range late {
			if runErr = rs.inject(sch, root, a); runErr != nil {
				break
			}
		}
	}
	rec.wait()
	rs.flushAnswer()

	res := &RunResult{RunID: m.runID, ConversationID: m.convID, Status: "succeeded", Outputs: rs.red.mapValue(rs.outputs),
		Answer: rs.red.text(rs.answer.String()), Usage: rs.usage, Steps: int(rs.steps.Load())}
	if res.Outputs == nil {
		res.Outputs = map[string]any{}
	}
	if modOut {
		s.moderateOutput(ctx, m, rs, res)
	} else if m.modNote != "" {
		s.markModeration(m.runID, "", m.modNote)
	}
	if !rs.unpriced && rs.cost > 0 || (!rs.unpriced && (rs.usage.InputTokens+rs.usage.OutputTokens) > 0) {
		c := float64(rs.cost) / 1e6
		res.Cost = &c
	}
	res.ElapsedMS = m.activeMS + s.now().Sub(partStart).Milliseconds()
	switch {
	case errors.Is(context.Cause(stopCtx), errStopRequested):
		res.Status = "stopped"
	case runErr == nil && len(sch.waits) > 0:
		waits, notes, err := s.pause(m, rs, sch, root, res)
		if err == nil {
			// A Stop that came after the steps ended found the run still
			// active and only cancelled its context: it wins over the pause.
			// Once deregistered, a later Stop finds the run waiting.
			s.deregister(m.runID, entry)
			if errors.Is(context.Cause(stopCtx), errStopRequested) {
				if _, _, err := s.stopStored(context.WithoutCancel(ctx), m.runID, func(_, _, _ string) bool { return true }, false); err == nil {
					res.Status = "stopped"
					return res
				} else if !errors.Is(err, identity.ErrNotFound) {
					s.log.Error("flows: stopping a paused run", "run", m.runID, "err", err)
				}
			}
			s.sendNotes(notes)
			res.Status, res.Waits = "waiting", waits
			return res
		}
		if errors.Is(err, errStopRequested) {
			res.Status = "stopped"
		} else {
			s.log.Error("flows: saving a paused run", "run", m.runID, "err", err)
			res.Status, res.Error, res.ErrorCode = "failed", "the run could not be saved to wait for a person", "wait_save_failed"
		}
	case runErr == nil:
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		res.Status, res.Error, res.ErrorCode = "failed", ErrTimeLimit.Error(), "time_limit"
	case stopCtx.Err() != nil || ctx.Err() != nil:
		res.Status = "stopped"
	default:
		res.Status, res.Error, res.ErrorCode = "failed", errText(runErr), codeOf(runErr)
		var ne *NodeError
		if errors.As(runErr, &ne) {
			res.ErrorNode, res.ErrorCode = ne.Node, ne.Code
		}
	}
	res.Error = rs.red.text(res.Error)
	s.finish(m.runID, res)
	if m.hadWaits || len(rs.newWaits) > 0 {
		s.closeWaits(m.runID)
	}
	return res
}

// finish writes a run's final state; res.ElapsedMS is already set. A run
// another process marked interrupted (its lease ran out) stays so.
func (s *Service) finish(runID string, res *RunResult) {
	out, _ := json.Marshal(clip(res.Outputs, 64<<10))
	var cost any
	if res.Cost != nil {
		cost = int64(*res.Cost*1e6 + 0.5)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var status string
	err := s.db.W.QueryRowContext(ctx, `UPDATE flow_runs SET status = CASE WHEN stop_requested = 1 THEN 'stopped' ELSE ? END,
		outputs_json = ?, answer = ?, error = CASE WHEN stop_requested = 1 THEN '' ELSE ? END,
		error_node = CASE WHEN stop_requested = 1 THEN '' ELSE ? END,
		tokens_in = ?, tokens_out = ?, cost_micros = ?, steps = ?, elapsed_ms = ?, finished_at = ?, lease_until = NULL
		WHERE id = ? AND status IN ('running', 'waiting') RETURNING status`,
		res.Status, string(out), res.Answer, res.Error, res.ErrorNode, res.Usage.InputTokens, res.Usage.OutputTokens, cost,
		res.Steps, res.ElapsedMS, s.now().UnixMilli(), runID).Scan(&status)
	if err == nil && status == "stopped" {
		res.Status, res.Error, res.ErrorNode, res.ErrorCode = status, "", "", ""
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.log.Warn("flows: saving run", "run", runID, "err", err)
	}
}

// recorder writes finished node runs in the background, in order.
type recorder struct {
	s     *Service
	runID string
	once  sync.Once
	ch    chan *NodeEvent
	done  chan struct{}
}

func (r *recorder) node(e *NodeEvent) {
	switch e.Status {
	case "succeeded", "failed", "skipped", "stopped", "retrying", "waiting":
	default:
		return
	}
	if e.full != nil {
		// Big outputs go to a file now, on this goroutine, so they do not
		// pile up in the queue; the recorder gets a copy that holds the path.
		c := copyEvent(e)
		c.full = nil
		if ref, ok := r.s.storeOutput(r.runID, e.ID, e.full); ok {
			c.ref, c.OutputsSize = ref, int64(len(e.full))
		}
		e = c
	}
	r.once.Do(func() {
		r.ch = make(chan *NodeEvent, 256)
		r.done = make(chan struct{})
		go r.loop()
	})
	r.ch <- e
}

func (r *recorder) loop() {
	defer close(r.done)
	for e := range r.ch {
		status := e.Status
		if status == "retrying" {
			status = "failed"
		}
		in, _ := json.Marshal(e.Inputs)
		out, _ := json.Marshal(e.Outputs)
		if e.Inputs == nil {
			in = []byte("{}")
		}
		if e.Outputs == nil {
			out = []byte("{}")
		}
		var iter any
		if e.Iteration != nil {
			iter = *e.Iteration
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := r.s.db.W.ExecContext(ctx, `INSERT INTO node_runs(id, run_id, node_id, node_type, title, parent_id, iteration, status, attempt,
			inputs_json, outputs_json, logs, error, handle, tokens_in, tokens_out, seq, started_at, elapsed_ms, outputs_ref, outputs_size)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET status = excluded.status, inputs_json = excluded.inputs_json, outputs_json = excluded.outputs_json,
				outputs_ref = excluded.outputs_ref, outputs_size = excluded.outputs_size, error = excluded.error, handle = excluded.handle, seq = excluded.seq, elapsed_ms = excluded.elapsed_ms`,
			e.ID, r.runID, e.NodeID, e.Type, e.Title, e.Parent, iter, status, max(e.Attempt, 1), string(in), string(out), e.Logs, e.Error, e.Handle,
			e.TokensIn, e.TokensOut, e.Seq, e.StartedAt.UnixMilli(), e.MS, e.ref, e.OutputsSize)
		cancel()
		if err != nil {
			r.s.log.Warn("flows: saving node run", "run", r.runID, "err", err)
		}
	}
}

func (r *recorder) wait() {
	if r.ch == nil {
		return
	}
	close(r.ch)
	<-r.done
}

// Stop cancels a run in progress or one waiting for a person. A viewer may
// stop only runs they started; an editor, any run of the flow.
func (s *Service) Stop(ctx context.Context, orbitID, actor, flowID, runID string) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return err
	}
	var starter sql.NullString
	err := s.db.R.QueryRowContext(ctx, `SELECT account_id FROM flow_runs WHERE id = ? AND orbit_id = ? AND flow_id = ?`,
		runID, orbitID, flowID).Scan(&starter)
	if err != nil {
		return notFound(err)
	}
	// A viewer stops only runs they started; an editor, any run of the orbit.
	if starter.String != actor {
		if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
			return err
		}
	}
	return s.stopRun(ctx, runID, func(o, f, _ string) bool { return o == orbitID && f == flowID })
}

// ---- conversations ----

func (s *Service) ownConversation(ctx context.Context, flowID, actor, endUser, convID string) error {
	var account, eu sql.NullString
	err := s.db.R.QueryRowContext(ctx, `SELECT account_id, end_user FROM flow_conversations WHERE id = ? AND flow_id = ?`, convID, flowID).
		Scan(&account, &eu)
	if err != nil {
		return notFound(err)
	}
	if (endUser != "" && eu.String != endUser) || (endUser == "" && account.String != actor) {
		return identity.ErrNotFound
	}
	return nil
}

// history returns the last turns of a conversation, oldest first.
func (s *Service) history(ctx context.Context, convID string) ([]llm.Message, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT query, answer FROM flow_runs WHERE conversation_id = ? AND status = 'succeeded'
		ORDER BY created_at DESC LIMIT 20`, convID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var turns [][2]string
	budget := 16000
	for rows.Next() {
		var q, a string
		if err := rows.Scan(&q, &a); err != nil {
			return nil, err
		}
		budget -= utf8.RuneCountInString(q) + utf8.RuneCountInString(a)
		if budget < 0 {
			break
		}
		turns = append(turns, [2]string{q, a})
	}
	var out []llm.Message
	for i := len(turns) - 1; i >= 0; i-- {
		out = append(out, llm.Message{Role: "user", Content: turns[i][0]}, llm.Message{Role: "assistant", Content: turns[i][1]})
	}
	return out, rows.Err()
}

// Conversation is a chat flow conversation.
type Conversation struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Conversations lists the actor's console conversations with a chat flow.
func (s *Service) Conversations(ctx context.Context, orbitID, actor, id string) ([]Conversation, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if _, err := s.get(ctx, orbitID, id); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, title, created_at, updated_at FROM flow_conversations
		WHERE flow_id = ? AND account_id = ? ORDER BY updated_at DESC LIMIT 100`, id, actor)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Conversation{}
	for rows.Next() {
		var c Conversation
		var created, updated int64
		if err := rows.Scan(&c.ID, &c.Title, &created, &updated); err != nil {
			return nil, err
		}
		c.CreatedAt, c.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteConversation removes a console conversation and its runs.
func (s *Service) DeleteConversation(ctx context.Context, orbitID, actor, id, convID string) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return err
	}
	if _, err := s.get(ctx, orbitID, id); err != nil {
		return err
	}
	res, err := s.db.W.ExecContext(ctx, `DELETE FROM flow_conversations WHERE id = ? AND flow_id = ? AND account_id = ?`, convID, id, actor)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return identity.ErrNotFound
	}
	return nil
}

// ---- run history ----

// RunSummary is a run in a list.
type RunSummary struct {
	ID             string    `json:"id"`
	Status         string    `json:"status"`
	Source         string    `json:"source"`
	Version        *int      `json:"version,omitempty"`
	ConversationID string    `json:"conversation_id,omitempty"`
	Query          string    `json:"query,omitempty"`
	Error          string    `json:"error,omitempty"`
	ErrorNode      string    `json:"error_node,omitempty"`
	TokensIn       int       `json:"tokens_in"`
	TokensOut      int       `json:"tokens_out"`
	Cost           *float64  `json:"cost,omitempty"`
	Steps          int       `json:"steps"`
	ElapsedMS      int64     `json:"elapsed_ms"`
	CreatedAt      time.Time `json:"created_at"`
}

// RunDetail is a run with its inputs, result and node trace.
type RunDetail struct {
	RunSummary
	Inputs  map[string]any `json:"inputs"`
	Outputs map[string]any `json:"outputs"`
	Answer  string         `json:"answer,omitempty"`
	Nodes   []NodeEvent    `json:"nodes"`
}

const runColumns = `r.id, r.status, r.source, v.number, COALESCE(r.conversation_id, ''), r.query, r.error, r.error_node,
	r.tokens_in, r.tokens_out, r.cost_micros, r.steps, r.elapsed_ms, r.created_at`

const runFrom = ` FROM flow_runs r LEFT JOIN flow_versions v ON v.id = r.version_id`

func scanRun(r scanner, extra ...any) (*RunSummary, error) {
	var s RunSummary
	var ver, cost sql.NullInt64
	var created int64
	dest := append([]any{&s.ID, &s.Status, &s.Source, &ver, &s.ConversationID, &s.Query, &s.Error, &s.ErrorNode,
		&s.TokensIn, &s.TokensOut, &cost, &s.Steps, &s.ElapsedMS, &created}, extra...)
	if err := r.Scan(dest...); err != nil {
		return nil, err
	}
	if ver.Valid {
		n := int(ver.Int64)
		s.Version = &n
	}
	if cost.Valid {
		c := float64(cost.Int64) / 1e6
		s.Cost = &c
	}
	s.CreatedAt = time.UnixMilli(created)
	return &s, nil
}

// Runs lists a flow's runs, newest first. conversationID narrows to one chat.
func (s *Service) Runs(ctx context.Context, orbitID, actor, id, conversationID string, limit int) ([]RunSummary, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if _, err := s.get(ctx, orbitID, id); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT ` + runColumns + runFrom + ` WHERE r.flow_id = ?`
	args := []any{id}
	if conversationID != "" {
		q += ` AND r.conversation_id = ?`
		args = append(args, conversationID)
		q += ` ORDER BY r.created_at ASC LIMIT ?`
	} else {
		q += ` ORDER BY r.created_at DESC LIMIT ?`
	}
	args = append(args, limit)
	rows, err := s.db.R.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []RunSummary{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// RunTrace returns one run with every node it ran.
func (s *Service) RunTrace(ctx context.Context, orbitID, actor, id, runID string) (*RunDetail, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	var inputs, outputs, answer string
	sum, err := scanRun(s.db.R.QueryRowContext(ctx, `SELECT `+runColumns+`, r.inputs_json, r.outputs_json, r.answer`+runFrom+`
		WHERE r.id = ? AND r.flow_id = ? AND r.orbit_id = ?`, runID, id, orbitID), &inputs, &outputs, &answer)
	if err != nil {
		return nil, notFound(err)
	}
	d := &RunDetail{RunSummary: *sum, Answer: answer, Nodes: []NodeEvent{}}
	_ = json.Unmarshal([]byte(inputs), &d.Inputs)
	_ = json.Unmarshal([]byte(outputs), &d.Outputs)
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, node_id, node_type, title, parent_id, iteration, status, attempt, inputs_json, outputs_json,
		logs, error, handle, tokens_in, tokens_out, seq, started_at, elapsed_ms, outputs_ref, outputs_size FROM node_runs WHERE run_id = ? ORDER BY seq LIMIT 5000`, runID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var e NodeEvent
		var iter sql.NullInt64
		var in, out, ref string
		var startedAt int64
		if err := rows.Scan(&e.ID, &e.NodeID, &e.Type, &e.Title, &e.Parent, &iter, &e.Status, &e.Attempt, &in, &out,
			&e.Logs, &e.Error, &e.Handle, &e.TokensIn, &e.TokensOut, &e.Seq, &startedAt, &e.MS, &ref, &e.OutputsSize); err != nil {
			return nil, err
		}
		if ref != "" {
			e.OutputsURL = fmt.Sprintf("/api/v1/orbits/%s/flows/%s/runs/%s/nodes/%s/outputs", orbitID, id, runID, e.ID)
		} else {
			e.OutputsSize = 0
		}
		if iter.Valid {
			i := int(iter.Int64)
			e.Iteration = &i
		}
		_ = json.Unmarshal([]byte(in), &e.Inputs)
		_ = json.Unmarshal([]byte(out), &e.Outputs)
		e.StartedAt = time.UnixMilli(startedAt)
		d.Nodes = append(d.Nodes, e)
	}
	return d, rows.Err()
}

// LatestDraftRun returns the actor's latest test run of the flow's draft from
// the console, with every node it ran, or nil when there is none. The
// variable inspector shows its values after a reload. Outputs are the stored
// ones: secrets are already hidden, and a big output is a preview with a link
// to the whole.
func (s *Service) LatestDraftRun(ctx context.Context, orbitID, actor, id string) (*RunDetail, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if _, err := s.get(ctx, orbitID, id); err != nil {
		return nil, err
	}
	var runID string
	err := s.db.R.QueryRowContext(ctx, `SELECT id FROM flow_runs
		WHERE flow_id = ? AND orbit_id = ? AND source = 'console' AND version_id IS NULL AND account_id = ?
		ORDER BY created_at DESC, id DESC LIMIT 1`, id, orbitID, actor).Scan(&runID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.RunTrace(ctx, orbitID, actor, id, runID)
}

// Validate checks a graph without saving it.
func (s *Service) Validate(ctx context.Context, orbitID, actor, kind string, raw json.RawMessage) ([]Issue, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	g, err := ParseGraph(raw)
	if err != nil {
		return nil, validation("graph", "invalid", err.Error())
	}
	issues := Check(g, kind)
	if issues == nil {
		issues = []Issue{}
	}
	return issues, nil
}

// sameStored reports whether two stored graphs are equal down to positions.
func sameStored(a, b string) bool {
	ga, err1 := ParseGraph([]byte(a))
	gb, err2 := ParseGraph([]byte(b))
	if err1 != nil || err2 != nil {
		return a == b
	}
	ja, _ := json.Marshal(ga)
	jb, _ := json.Marshal(gb)
	return bytes.Equal(ja, jb)
}
