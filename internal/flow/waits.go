package flow

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"mercury/internal/identity"
	"mercury/internal/llm"
)

// Waits: a run that reaches a human step saves its state, gets the status
// "waiting" and leaves memory and its run slot. An answer (or the timeout)
// resumes it on the same run id: see docs/engine.md, «Ждать человека».

// WaitTokenPrefix starts every token of a wait's link.
const WaitTokenPrefix = "fw_"

// Errors with their own meaning for the API.
var (
	// ErrWaitClosed means the wait was answered, ran out of time or was
	// cancelled with its run.
	ErrWaitClosed    = errors.New("this request is closed: it was answered, it ran out of time or the run was stopped")
	errNothingToFeed = errors.New("no answers to feed into the run")
)

// Notification tells people that a run waits for them.
type Notification struct {
	OrbitID, FlowID, FlowName, RunID, WaitID string
	Title, Text, Link                        string
	Email                                    []string
	TelegramChat                             string
	ExpiresAt                                time.Time
}

// Notifier sends notifications (email, Telegram).
type Notifier interface {
	Notify(ctx context.Context, n Notification) error
}

// WaitInfo is a wait in a run's result. Link holds the token: it reaches
// whoever started the run and the people notified, and nobody else.
type WaitInfo struct {
	ID        string    `json:"id"`
	NodeID    string    `json:"node_id"`
	Title     string    `json:"title"`
	Link      string    `json:"link"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Wait is a wait as the console lists it.
type Wait struct {
	ID          string         `json:"id"`
	RunID       string         `json:"run_id"`
	NodeID      string         `json:"node_id"`
	Title       string         `json:"title"`
	Message     string         `json:"message"`
	Fields      []InputField   `json:"fields"`
	Status      string         `json:"status"` // waiting | answered | expired | cancelled
	CreatedAt   time.Time      `json:"created_at"`
	ExpiresAt   time.Time      `json:"expires_at"`
	AnsweredAt  *time.Time     `json:"answered_at"`
	RespondedBy string         `json:"responded_by"`
	Values      map[string]any `json:"values"`
	NotifyError string         `json:"notify_error"`
}

// PublicWait is what the page behind a wait's link shows.
type PublicWait struct {
	FlowName    string       `json:"flow_name"`
	Title       string       `json:"title"`
	Message     string       `json:"message"`
	Fields      []InputField `json:"fields"`
	SubmitLabel string       `json:"submit_label"`
	Status      string       `json:"status"`
	ExpiresAt   time.Time    `json:"expires_at"`
	// OrbitID is for the server, which adds the orbit's brand to the page; it
	// is not sent to the visitor.
	OrbitID string `json:"-"`
}

// snapshot is a paused run's state, kept in flow_run_state.state_json.
type snapshot struct {
	// Values are the outputs of finished steps, the start form and sys.
	Values map[string]map[string]any `json:"values"`
	// Edges holds every decided edge ("source|handle|target") as taken (1)
	// or skipped (2); an edge not listed is undecided.
	Edges map[string]int `json:"edges"`
	// Ready are steps that could start but did not, because the run paused.
	Ready []string `json:"ready"`
	// Waits maps each human step waiting for a person to its wait.
	Waits    map[string]string `json:"waits"`
	Outputs  map[string]any    `json:"outputs"`
	Usage    llm.Usage         `json:"usage"`
	Cost     int64             `json:"cost"`
	Unpriced bool              `json:"unpriced"`
	Steps    int64             `json:"steps"`
	Seq      int64             `json:"seq"`
	ActiveMS int64             `json:"active_ms"`
	Limits   struct {
		MaxSteps  int   `json:"max_steps"`
		TimeoutMS int64 `json:"timeout_ms"`
		Parallel  int   `json:"parallel"`
	} `json:"limits"`
}

func edgeKey(e *Edge) string { return e.Source + "|" + e.SourceHandle + "|" + e.Target }

func newWaitToken() (string, []byte) {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	tok := WaitTokenPrefix + base64.RawURLEncoding.EncodeToString(b)
	h := sha256.Sum256([]byte(tok))
	return tok, h[:]
}

func hashWaitToken(tok string) []byte {
	h := sha256.Sum256([]byte(tok))
	return h[:]
}

func (s *Service) link(token string) string { return s.publicURL + "/w/" + token }

// pause saves a run that waits for a person: its state, the new waits and
// the status "waiting", in one transaction. It returns the notifications to
// send: the caller sends them unless the run was stopped meanwhile.
func (s *Service) pause(m *runMeta, rs *runState, sch *sched, root *scope, res *RunResult) ([]WaitInfo, []Notification, error) {
	snap := snapshot{Values: map[string]map[string]any{}, Edges: map[string]int{}, Ready: []string{}, Waits: sch.waits,
		Outputs: rs.outputs, Usage: rs.usage, Cost: rs.cost, Unpriced: rs.unpriced, Steps: rs.steps.Load(), Seq: rs.seq.Load(),
		ActiveMS: res.ElapsedMS}
	snap.Limits.MaxSteps, snap.Limits.TimeoutMS, snap.Limits.Parallel = m.limits.MaxSteps, m.limits.Timeout.Milliseconds(), m.limits.Parallel
	root.mu.RLock()
	for k, v := range root.vals {
		if k == "env" {
			continue // secrets are read again from the graph on resume, never saved in clear
		}
		snap.Values[k] = v
	}
	root.mu.RUnlock()
	for e, st := range sch.state {
		snap.Edges[edgeKey(e)] = st
	}
	for _, n := range sch.ready {
		snap.Ready = append(snap.Ready, n.ID)
	}
	stateRaw, err := json.Marshal(snap)
	if err != nil {
		return nil, nil, err
	}
	state := string(stateRaw)
	if rs.red != nil {
		if state, err = s.sealState(context.WithoutCancel(context.Background()), m.orbitID, m.runID, stateRaw); err != nil {
			return nil, nil, err
		}
	}
	var graph any
	if m.versionID == "" {
		graph = m.graphJSON
	}
	now := s.now()
	type stored struct {
		w     *newWait
		token string
		info  WaitInfo
	}
	var list []stored
	out, _ := json.Marshal(clip(res.Outputs, 64<<10))
	var cost any
	if res.Cost != nil {
		cost = int64(*res.Cost*1e6 + 0.5)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		list = list[:0]
		if _, err := tx.ExecContext(ctx, `INSERT INTO flow_run_state(run_id, state_json, graph_json, updated_at) VALUES (?, ?, ?, ?)
			ON CONFLICT(run_id) DO UPDATE SET state_json = excluded.state_json, graph_json = excluded.graph_json, updated_at = excluded.updated_at`,
			m.runID, state, graph, now.UnixMilli()); err != nil {
			return err
		}
		for _, w := range rs.newWaits {
			tok, hash := newWaitToken()
			expires := now.Add(w.timeout)
			fields, _ := json.Marshal(w.fields)
			if _, err := tx.ExecContext(ctx, `INSERT INTO flow_waits(id, orbit_id, flow_id, run_id, node_id, token_hash, title, message,
				fields_json, submit_label, on_timeout, status, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'waiting', ?, ?)`,
				w.id, m.orbitID, m.flowID, m.runID, w.nodeID, hash, w.title, w.message, string(fields), w.submitLabel, w.onTimeout,
				w.createdAt.UnixMilli(), expires.UnixMilli()); err != nil {
				return err
			}
			list = append(list, stored{w: w, token: tok, info: WaitInfo{ID: w.id, NodeID: w.nodeID, Title: w.title,
				Link: s.link(tok), ExpiresAt: time.UnixMilli(expires.UnixMilli()).UTC()}})
		}
		r, err := tx.ExecContext(ctx, `UPDATE flow_runs SET status = 'waiting', outputs_json = ?, tokens_in = ?, tokens_out = ?, cost_micros = ?,
			steps = ?, elapsed_ms = ? WHERE id = ? AND status = 'running' AND stop_requested = 0`,
			string(out), res.Usage.InputTokens, res.Usage.OutputTokens, cost, res.Steps, res.ElapsedMS, m.runID)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			var requested int
			err = tx.QueryRowContext(ctx, `SELECT stop_requested FROM flow_runs WHERE id = ?`, m.runID).Scan(&requested)
			if err != nil {
				return notFound(err)
			}
			if requested != 0 {
				return errStopRequested
			}
			return errors.New("the run is no longer running")
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	infos := make([]WaitInfo, len(list))
	var notes []Notification
	for i, x := range list {
		infos[i] = x.info
		if s.notifier != nil && (len(x.w.emails) > 0 || x.w.telegram != "") {
			notes = append(notes, Notification{OrbitID: m.orbitID, FlowID: m.flowID, FlowName: m.flowName, RunID: m.runID, WaitID: x.w.id,
				Title: x.w.title, Text: x.w.message, Link: x.info.Link, Email: x.w.emails, TelegramChat: x.w.telegram, ExpiresAt: x.info.ExpiresAt})
		}
	}
	return infos, notes, nil
}

// sendNotes sends notifications in the background.
func (s *Service) sendNotes(notes []Notification) {
	for _, n := range notes {
		s.bg.Add(1)
		go func() {
			defer s.bg.Done()
			s.notify(n)
		}()
	}
}

// notify sends one notification. A failure is logged and shown on the wait;
// it never touches the run.
func (s *Service) notify(n Notification) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err := func() (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = errors.New("the notifier failed")
			}
		}()
		return s.notifier.Notify(ctx, n)
	}()
	if err == nil {
		return
	}
	s.log.Warn("flows: notifying about a wait", "run", n.RunID, "wait", n.WaitID, "err", err)
	msg := err.Error()
	if len(msg) > 1000 {
		msg = msg[:1000]
	}
	if _, err := s.db.W.ExecContext(ctx, `UPDATE flow_waits SET notify_error = ? WHERE id = ?`, strings.ToValidUTF8(msg, ""), n.WaitID); err != nil {
		s.log.Warn("flows: saving a notification error", "wait", n.WaitID, "err", err)
	}
}

// closeWaits tidies up after a run that had waits ended: open waits are
// cancelled, trace entries still marked waiting are stopped, and the saved
// state goes.
func (s *Service) closeWaits(runID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE flow_waits SET status = 'cancelled' WHERE run_id = ? AND status = 'waiting'`, runID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE node_runs SET status = 'stopped' WHERE run_id = ? AND status = 'waiting'`, runID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM flow_run_state WHERE run_id = ?`, runID)
		return err
	})
	if err != nil {
		s.log.Warn("flows: closing waits", "run", runID, "err", err)
	}
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// claimAnswers takes the answers (and timeouts) of a run's waits that no
// part of the run has used yet, marking them used, oldest first.
func (s *Service) claimAnswers(ctx context.Context, runID string) ([]*answered, error) {
	var out []*answered
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = claimAnswersTx(ctx, tx, runID, s.now())
		return err
	})
	return out, err
}

func claimAnswersTx(ctx context.Context, q querier, runID string, now time.Time) ([]*answered, error) {
	rows, err := q.QueryContext(ctx, `UPDATE flow_waits SET resumed_at = ? WHERE run_id = ? AND status IN ('answered', 'expired') AND resumed_at IS NULL
		RETURNING id, node_id, status, values_json, responded_by, COALESCE(answered_at, expires_at), created_at, title, message, fields_json`,
		now.UnixMilli(), runID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*answered
	for rows.Next() {
		var a answered
		var status, values, title, message, fields string
		var at, created int64
		if err := rows.Scan(&a.waitID, &a.nodeID, &status, &values, &a.by, &at, &created, &title, &message, &fields); err != nil {
			return nil, err
		}
		a.expired = status == "expired"
		a.at, a.createdAt = time.UnixMilli(at), time.UnixMilli(created)
		var fs []InputField
		_ = json.Unmarshal([]byte(fields), &fs)
		if fs == nil {
			fs = []InputField{}
		}
		if a.expired {
			a.values = emptyAnswer(fs)
		} else if err := json.Unmarshal([]byte(values), &a.values); err != nil || a.values == nil {
			a.values = map[string]any{}
		}
		a.inputs = waitInputs(title, message, fs)
		out = append(out, &a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].at.Before(out[j].at) })
	return out, nil
}

// kick resumes a run in the background. When the server is busy the answer
// stays stored, and the wait loop tries again.
func (s *Service) kick(runID string) {
	s.bg.Add(1)
	go func() {
		defer s.bg.Done()
		if err := s.resume(runID); err != nil && !errors.Is(err, ErrBusy) && !errors.Is(err, errNothingToFeed) {
			s.log.Error("flows: resuming a run", "run", runID, "err", err)
		}
	}()
}

// resume goes on with a waiting run that has answers (or timeouts) not yet
// used. It takes a run slot like any run; a compare-and-set on the run's
// status lets exactly one caller resume it.
func (s *Service) resume(runID string) error {
	select {
	case s.sem <- struct{}{}:
	default:
		return ErrBusy
	}
	defer func() { <-s.sem }()
	ctx := context.Background()
	// The run is stoppable from the moment it is running again, before its
	// steps start: a Stop then cancels runCtx.
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	entry := &activeRun{cancel: func() { cancel(errStopRequested) }}
	defer s.deregister(runID, entry)

	m := &runMeta{runID: runID, hadWaits: true}
	var feed []*answered
	var stateJSON string
	var graphJSON, versionID, endUser sql.NullString
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `UPDATE flow_runs SET status = 'running', lease_until = ? WHERE id = ? AND status = 'waiting'
			AND EXISTS (SELECT 1 FROM flow_waits WHERE run_id = ? AND status IN ('answered', 'expired') AND resumed_at IS NULL)`,
			s.now().Add(runLease).UnixMilli(), runID, runID)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return errNothingToFeed
		}
		if feed, err = claimAnswersTx(ctx, tx, runID, s.now()); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT r.flow_id, r.orbit_id, r.version_id, r.source, r.origin, r.end_user, f.name, f.kind, st.state_json, st.graph_json
			FROM flow_runs r JOIN flows f ON f.id = r.flow_id JOIN flow_run_state st ON st.run_id = r.id WHERE r.id = ?`, runID).
			Scan(&m.flowID, &m.orbitID, &versionID, &m.source, &m.origin, &endUser, &m.flowName, &m.kind, &stateJSON, &graphJSON); err != nil {
			return err
		}
		// Registered before the commit: a Stop that finds the run running
		// finds it active too.
		entry.orbitID, entry.flowID, entry.endUser = m.orbitID, m.flowID, endUser.String
		s.register(runID, entry)
		return nil
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// The state is gone: nothing can go on. Say so on the run.
			s.failLost(runID)
		}
		return err
	}
	m.versionID, m.endUser = versionID.String, endUser.String

	res := s.resumeParts(runCtx, m, stateJSON, graphJSON.String, feed)
	s.ended(m, res)
	return nil
}

// resumeParts rebuilds a paused run from its state and runs the next part.
func (s *Service) resumeParts(ctx context.Context, m *runMeta, stateJSON, graphJSON string, feed []*answered) *RunResult {
	fail := func(msg string) *RunResult {
		res := &RunResult{RunID: m.runID, Status: "failed", Error: msg, ErrorCode: "resume_failed", Outputs: map[string]any{}}
		s.finish(m.runID, res)
		s.closeWaits(m.runID)
		return res
	}
	var snap snapshot
	stateJSON, err := s.openState(context.WithoutCancel(ctx), m.orbitID, m.runID, stateJSON)
	if err != nil {
		return fail("the saved state of the run cannot be read")
	}
	if err := json.Unmarshal([]byte(stateJSON), &snap); err != nil {
		return fail("the saved state of the run cannot be read")
	}
	raw := graphJSON
	if m.versionID != "" {
		// Not ctx: a run stopped while resuming ends stopped, not failed.
		if err := s.db.R.QueryRowContext(context.WithoutCancel(ctx), `SELECT graph_json FROM flow_versions WHERE id = ?`, m.versionID).Scan(&raw); err != nil {
			return fail("the version of the flow this run used is gone")
		}
	} else {
		m.graphJSON = graphJSON
	}
	g, err := ParseGraph([]byte(raw))
	if err != nil {
		return fail("the graph of the run cannot be read")
	}
	cg, _ := compile(g, m.kind)
	if cg == nil {
		return fail("the graph of the run has errors")
	}
	m.limits = Limits{MaxSteps: snap.Limits.MaxSteps, Timeout: time.Duration(snap.Limits.TimeoutMS) * time.Millisecond, Parallel: snap.Limits.Parallel}
	if m.limits.MaxSteps <= 0 {
		m.limits.MaxSteps = DefaultLimits.MaxSteps
	}
	if m.limits.Timeout <= 0 {
		m.limits.Timeout = DefaultLimits.Timeout
	}
	if m.limits.Parallel <= 0 {
		m.limits.Parallel = DefaultLimits.Parallel
	}
	m.activeMS = snap.ActiveMS

	env, secretVals, err := s.openEnv(ctx, m.orbitID, m.flowID, g.Env)
	if err != nil {
		return fail("the environment of the run cannot be read")
	}
	rs := &runState{id: m.runID, flowID: m.flowID, orbitID: m.orbitID, source: m.source, g: cg, svc: s.svc, limits: m.limits,
		streamed: map[string]bool{}, now: s.now, outputs: snap.Outputs, usage: snap.Usage, cost: snap.Cost, unpriced: snap.Unpriced,
		red: newRedactor(secretVals)}
	rs.steps.Store(snap.Steps)
	rs.seq.Store(snap.Seq)
	root := newScope(nil)
	for k, v := range snap.Values {
		root.set(k, v)
	}
	root.set("env", env)
	sch := &sched{r: rs, state: map[*Edge]int{}, pending: map[string]int{}, waits: map[string]string{}}
	for _, n := range cg.order {
		if n.Parent != "" {
			continue
		}
		for _, e := range n.out {
			if st, ok := snap.Edges[edgeKey(e)]; ok {
				sch.state[e] = st
			}
		}
	}
	for _, n := range cg.order {
		if n.Parent != "" {
			continue
		}
		left := 0
		for _, e := range n.in {
			if _, ok := sch.state[e]; !ok {
				left++
			}
		}
		sch.pending[n.ID] = left
	}
	for _, id := range snap.Ready {
		if n := cg.nodes[id]; n != nil {
			sch.ready = append(sch.ready, n)
		}
	}
	for node, wait := range snap.Waits {
		if cg.nodes[node] != nil {
			sch.waits[node] = wait
		}
	}
	return s.execute(ctx, m, rs, root, sch, feed, nil)
}

// failLost ends a run whose saved state is missing.
func (s *Service) failLost(runID string) {
	res := &RunResult{RunID: runID, Status: "failed", Error: "the saved state of the run is missing", ErrorCode: "resume_failed", Outputs: map[string]any{}}
	s.finish(runID, res)
	s.closeWaits(runID)
}

// ---- answers ----

type waitRow struct {
	id, orbitID, flowID, runID, nodeID string
	title, message, submitLabel        string
	fields                             []InputField
	status                             string
	createdAt, expiresAt               time.Time
	answeredAt                         *time.Time
	respondedBy, notifyError           string
	values                             map[string]any
	flowName                           string
}

const waitColumns = `w.id, w.orbit_id, w.flow_id, w.run_id, w.node_id, w.title, w.message, w.submit_label, w.fields_json, w.status,
	w.created_at, w.expires_at, w.answered_at, w.responded_by, w.notify_error, w.values_json, f.name
	FROM flow_waits w JOIN flows f ON f.id = w.flow_id`

func scanWait(r scanner) (*waitRow, error) {
	var w waitRow
	var fields, values string
	var created, expires int64
	var answeredAt sql.NullInt64
	if err := r.Scan(&w.id, &w.orbitID, &w.flowID, &w.runID, &w.nodeID, &w.title, &w.message, &w.submitLabel, &fields, &w.status,
		&created, &expires, &answeredAt, &w.respondedBy, &w.notifyError, &values, &w.flowName); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(fields), &w.fields)
	if w.fields == nil {
		w.fields = []InputField{}
	}
	_ = json.Unmarshal([]byte(values), &w.values)
	if w.values == nil {
		w.values = map[string]any{}
	}
	w.createdAt, w.expiresAt = time.UnixMilli(created).UTC(), time.UnixMilli(expires).UTC()
	if answeredAt.Valid {
		t := time.UnixMilli(answeredAt.Int64).UTC()
		w.answeredAt = &t
	}
	return &w, nil
}

// status tells a wait's state; one that ran out of time but was not yet
// picked up by the wait loop already shows as expired.
func (s *Service) waitStatus(w *waitRow) string {
	if w.status == "waiting" && !s.now().Before(w.expiresAt) {
		return "expired"
	}
	return w.status
}

// answer stores a person's answer to a wait and resumes its run. Only one
// answer wins: a compare-and-set on the status refuses the rest.
func (s *Service) answer(ctx context.Context, w *waitRow, values map[string]any, by string) error {
	if s.waitStatus(w) != "waiting" {
		return ErrWaitClosed
	}
	st := startNode{Inputs: w.fields}
	clean, err := st.cleanInputs(values)
	if err != nil {
		var ie *InputError
		if errors.As(err, &ie) {
			return validation("values."+ie.Field, ie.Reason, err.Error())
		}
		return err
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return err
	}
	now := s.now()
	r, err := s.db.W.ExecContext(ctx, `UPDATE flow_waits SET status = 'answered', values_json = ?, responded_by = ?, answered_at = ?
		WHERE id = ? AND status = 'waiting' AND expires_at > ?`, string(raw), by, now.UnixMilli(), w.id, now.UnixMilli())
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrWaitClosed
	}
	s.kick(w.runID)
	return nil
}

func (s *Service) waitByToken(ctx context.Context, token string) (*waitRow, error) {
	if !strings.HasPrefix(token, WaitTokenPrefix) || len(token) > 100 {
		return nil, identity.ErrNotFound
	}
	w, err := scanWait(s.db.R.QueryRowContext(ctx, `SELECT `+waitColumns+` WHERE w.token_hash = ?`, hashWaitToken(token)))
	return w, notFound(err)
}

// PublicWait shows the form behind a wait's link. No account is needed: the
// link is the key.
func (s *Service) PublicWait(ctx context.Context, token string) (*PublicWait, error) {
	w, err := s.waitByToken(ctx, token)
	if err != nil {
		return nil, err
	}
	return &PublicWait{FlowName: w.flowName, Title: w.title, Message: w.message, Fields: w.fields, SubmitLabel: w.submitLabel,
		Status: s.waitStatus(w), ExpiresAt: w.expiresAt, OrbitID: w.orbitID}, nil
}

// AnswerByToken answers a wait through its link; responded_by is "link".
func (s *Service) AnswerByToken(ctx context.Context, token string, values map[string]any) error {
	w, err := s.waitByToken(ctx, token)
	if err != nil {
		return err
	}
	return s.answer(ctx, w, values, "link")
}

// Respond answers a wait from the console; responded_by is the account's email.
func (s *Service) Respond(ctx context.Context, orbitID, actor, flowID, waitID string, values map[string]any) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return err
	}
	w, err := scanWait(s.db.R.QueryRowContext(ctx, `SELECT `+waitColumns+` WHERE w.id = ? AND w.flow_id = ? AND w.orbit_id = ?`,
		waitID, flowID, orbitID))
	if err != nil {
		return notFound(err)
	}
	var email string
	if err := s.db.R.QueryRowContext(ctx, `SELECT email FROM accounts WHERE id = ?`, actor).Scan(&email); err != nil {
		return notFound(err)
	}
	return s.answer(ctx, w, values, email)
}

// Waits lists a flow's waits, newest first; status narrows the list.
func (s *Service) Waits(ctx context.Context, orbitID, actor, flowID, status string) ([]Wait, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if _, err := s.get(ctx, orbitID, flowID); err != nil {
		return nil, err
	}
	q := `SELECT ` + waitColumns + ` WHERE w.flow_id = ? AND w.orbit_id = ?`
	args := []any{flowID, orbitID}
	now := s.now().UnixMilli()
	switch status {
	case "":
	case "waiting":
		q += ` AND w.status = 'waiting' AND w.expires_at > ?`
		args = append(args, now)
	case "expired":
		q += ` AND (w.status = 'expired' OR (w.status = 'waiting' AND w.expires_at <= ?))`
		args = append(args, now)
	case "answered", "cancelled":
		q += ` AND w.status = ?`
		args = append(args, status)
	default:
		return nil, validation("status", "invalid", "status is waiting, answered, expired or cancelled")
	}
	q += ` ORDER BY w.created_at DESC, w.id DESC LIMIT 100`
	rows, err := s.db.R.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Wait{}
	for rows.Next() {
		w, err := scanWait(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, Wait{ID: w.id, RunID: w.runID, NodeID: w.nodeID, Title: w.title, Message: w.message, Fields: w.fields,
			Status: s.waitStatus(w), CreatedAt: w.createdAt, ExpiresAt: w.expiresAt, AnsweredAt: w.answeredAt,
			RespondedBy: w.respondedBy, Values: w.values, NotifyError: w.notifyError})
	}
	return out, rows.Err()
}

// ---- stopping ----

// stopRun stops a run in progress (its context is cancelled) or one that
// waits for a person. match checks the run's orbit, flow and end user
// against the caller.
func (s *Service) stopRun(ctx context.Context, runID string, match func(orbitID, flowID, endUser string) bool) error {
	s.mu.Lock()
	a := s.active[runID]
	if a != nil && match(a.orbitID, a.flowID, a.endUser) {
		a.cancel()
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()

	m, res, err := s.stopStored(ctx, runID, match, true)
	if err == nil && res != nil {
		s.ended(m, res)
	}
	return err
}

// stopStored stops a waiting run or queues cancellation for the owner of a
// running flow. Lock the shared row so pausing and resuming cannot race the decision.
func (s *Service) stopStored(ctx context.Context, runID string, match func(orbitID, flowID, endUser string) bool, requestRunning bool) (*runMeta, *RunResult, error) {
	m := &runMeta{runID: runID}
	var endUser sql.NullString
	var outputs string
	var queued bool
	res := &RunResult{RunID: runID, Status: "stopped", Outputs: map[string]any{}}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		queued = false
		if _, err := tx.ExecContext(ctx, `UPDATE flow_runs SET stop_requested = stop_requested WHERE id = ?`, runID); err != nil {
			return err
		}
		var status string
		err := tx.QueryRowContext(ctx, `SELECT orbit_id, flow_id, end_user, source, status, outputs_json, tokens_in, tokens_out, steps, elapsed_ms
			FROM flow_runs WHERE id = ?`, runID).
			Scan(&m.orbitID, &m.flowID, &endUser, &m.source, &status, &outputs, &res.Usage.InputTokens, &res.Usage.OutputTokens, &res.Steps, &res.ElapsedMS)
		if err != nil {
			return notFound(err)
		}
		m.endUser = endUser.String
		if !match(m.orbitID, m.flowID, m.endUser) {
			return identity.ErrNotFound
		}
		if status == "running" && requestRunning {
			queued = true
			_, err := tx.ExecContext(ctx, `UPDATE flow_runs SET stop_requested = 1 WHERE id = ?`, runID)
			return err
		}
		if status != "waiting" {
			return identity.ErrNotFound
		}
		if _, err := tx.ExecContext(ctx, `UPDATE flow_runs SET status = 'stopped', finished_at = ? WHERE id = ?`, s.now().UnixMilli(), runID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE flow_waits SET status = 'cancelled' WHERE run_id = ? AND status = 'waiting'`, runID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE node_runs SET status = 'stopped' WHERE run_id = ? AND status = 'waiting'`, runID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM flow_run_state WHERE run_id = ?`, runID)
		return err
	})
	if err != nil || queued {
		return nil, nil, err
	}
	_ = json.Unmarshal([]byte(outputs), &res.Outputs)
	if res.Outputs == nil {
		res.Outputs = map[string]any{}
	}
	return m, res, nil
}

// ---- the wait loop ----

// RunWaits checks waits every tick until ctx is cancelled: it expires waits
// whose time ran out and resumes runs whose answers are not yet in them
// (the server was busy, or an answer came while the run went on).
func (s *Service) RunWaits(ctx context.Context) {
	t := time.NewTicker(s.waitTick)
	defer t.Stop()
	for {
		s.TickWaits(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// TickWaits does one round of RunWaits. Several replicas may call it: a
// compare-and-set on a wait's status lets exactly one of them expire it,
// and one on the run's status lets exactly one resume it. It also marks runs
// whose lease ran out as interrupted.
func (s *Service) TickWaits(ctx context.Context) {
	s.interruptLost(ctx)
	now := s.now().UnixMilli()
	rows, err := s.db.R.QueryContext(ctx, `SELECT id FROM flow_waits WHERE status = 'waiting' AND expires_at <= ? ORDER BY expires_at LIMIT 200`, now)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("flows: due waits", "err", err)
		}
		return
	}
	var due []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			due = append(due, id)
		}
	}
	_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
	for _, id := range due {
		if _, err := s.db.W.ExecContext(ctx, `UPDATE flow_waits SET status = 'expired' WHERE id = ? AND status = 'waiting'`, id); err != nil {
			if ctx.Err() == nil {
				s.log.Error("flows: expiring a wait", "wait", id, "err", err)
			}
			return
		}
	}
	rows, err = s.db.R.QueryContext(ctx, `SELECT DISTINCT w.run_id FROM flow_waits w JOIN flow_runs r ON r.id = w.run_id
		WHERE w.status IN ('answered', 'expired') AND w.resumed_at IS NULL AND r.status = 'waiting' LIMIT 200`)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("flows: answered waits", "err", err)
		}
		return
	}
	var runs []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			runs = append(runs, id)
		}
	}
	_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
	for _, id := range runs {
		if len(s.sem) == cap(s.sem) {
			return // busy: the next tick tries again
		}
		s.kick(id)
	}
}
