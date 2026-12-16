package flow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mercury/internal/library/meta"
	"mercury/internal/llm"
)

// Output describes one value a node publishes.
type Output struct {
	Name string `json:"name"`
	Type string `json:"type"` // string, number, boolean, object, array, any
}

// spec is a node type's settings and behaviour.
type spec interface {
	// check validates settings and references.
	check(c *checker, n *cnode, cg *compiled)
	// outputs lists the node's outputs; nil means "not known in advance".
	outputs(n *cnode) []Output
	// handles lists the node's output handles; "" is the plain one.
	handles() []string
	// run does the work.
	run(ctx context.Context, x *exec) (*result, error)
}

// result is what a node run produced.
type result struct {
	outputs map[string]any
	handle  string
	inputs  map[string]any // what the node worked with, for the trace
	logs    string
	usage   llm.Usage
	cost    int64
	priced  bool
	calls   int // model calls, for priced
}

// NodeError is a node failure that stopped the run.
type NodeError struct {
	Node  string
	Title string
	Code  string
	Err   error
}

func (e *NodeError) Error() string { return fmt.Sprintf("%s: %v", e.Title, e.Err) }
func (e *NodeError) Unwrap() error { return e.Err }

// Limit errors.
var (
	ErrStepLimit = errors.New("the run used all its steps")
	ErrTimeLimit = errors.New("the run took longer than its time limit")
)

// codeOf gives an error a stable code for traces and error branches.
func codeOf(err error) string {
	var ce interface{ ErrorCode() string }
	if errors.As(err, &ce) {
		return ce.ErrorCode()
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, ErrStepLimit):
		return "step_limit"
	}
	return "node_failed"
}

// Event is something that happened in a run, sent to the client as it happens.
type Event struct {
	Type   string     `json:"type"` // node | answer
	Node   *NodeEvent `json:"node,omitempty"`
	Answer string     `json:"answer,omitempty"`
}

// NodeEvent is a node starting, finishing, failing or being skipped.
type NodeEvent struct {
	ID        string         `json:"id"`
	NodeID    string         `json:"node_id"`
	Type      string         `json:"node_type"`
	Title     string         `json:"title"`
	Parent    string         `json:"parent,omitempty"`
	Iteration *int           `json:"iteration,omitempty"`
	Status    string         `json:"status"` // running | succeeded | failed | skipped | stopped | retrying
	Attempt   int            `json:"attempt"`
	Inputs    map[string]any `json:"inputs,omitempty"`
	Outputs   map[string]any `json:"outputs,omitempty"`
	Logs      string         `json:"logs,omitempty"`
	Error     string         `json:"error,omitempty"`
	Handle    string         `json:"handle,omitempty"`
	TokensIn  int            `json:"tokens_in,omitempty"`
	TokensOut int            `json:"tokens_out,omitempty"`
	StartedAt time.Time      `json:"started_at"`
	MS        int64          `json:"ms"`
	Seq       int64          `json:"seq"`
	// OutputsSize and OutputsURL tell that the outputs above are a preview
	// and the whole JSON, OutputsSize bytes, is at OutputsURL. Set when a run
	// is read back; empty while it goes on.
	OutputsSize int64  `json:"outputs_size,omitempty"`
	OutputsURL  string `json:"outputs_url,omitempty"`

	// full is the JSON of outputs too big for the trace; the recorder files
	// it. ref is where it went.
	full []byte
	ref  string
}

// Services are what nodes need from the rest of Mercury.
type Services interface {
	Generate(ctx context.Context, c GenerateCall) (*GenerateResult, error)
	Agent(ctx context.Context, c AgentCall) (*AgentResult, error)
	Search(ctx context.Context, orbitID string, c SearchCall) ([]Passage, error)
	Tool(ctx context.Context, orbitID, connectorID, tool string, args map[string]any) (text string, failed bool, err error)
	HTTP(staticHost bool) HTTPDoer
	Code(ctx context.Context, code string, input map[string]any, timeout time.Duration) (map[string]any, string, error)
}

// SearchCall is one knowledge search. Zero TopK and MinScore take the
// libraries' own settings; a nil Filter searches every document.
type SearchCall struct {
	Libraries []string
	Query     string
	TopK      int
	MinScore  float64
	Filter    *meta.Filter
}

// GenerateCall is one model call.
type GenerateCall struct {
	OrbitID, FlowID, Source string
	CredentialID, Model     string
	Request                 llm.Request
	OnDelta                 func(string) error
}

// GenerateResult is a model's reply with what it cost.
type GenerateResult struct {
	Text   string
	Usage  llm.Usage
	Cost   int64
	Priced bool
}

// AgentCall runs an agent with tools.
type AgentCall struct {
	OrbitID, FlowID, Source string
	CredentialID, Model     string
	System, Prompt          string
	Tools                   []ToolRef
	MaxSteps                int
	Params                  llm.Params
}

// ToolRef picks tools from a connector, as in an assistant's agent settings.
type ToolRef struct {
	Connector string   `json:"connector"`
	Tools     []string `json:"tools,omitempty"`
}

// AgentResult is the agent's answer and the steps it took.
type AgentResult struct {
	Text   string
	Steps  []any
	Usage  llm.Usage
	Cost   int64
	Priced bool
}

// Passage is a found piece of a library.
type Passage struct {
	N        int     `json:"n"`
	Document string  `json:"document"`
	Library  string  `json:"library_id"`
	Page     int     `json:"page,omitempty"`
	Score    float64 `json:"score"`
	Content  string  `json:"content"`
}

// Limits bound one run.
type Limits struct {
	MaxSteps int
	Timeout  time.Duration
	Parallel int
}

// DefaultLimits apply when a run does not set its own.
// MaxSteps leaves room for a loop at its 1000-item limit with a few steps
// inside; graphs have no cycles, so a run cannot grow past it by itself.
var DefaultLimits = Limits{MaxSteps: 5000, Timeout: 10 * time.Minute, Parallel: 4}

// runState is one run of a compiled graph.
type runState struct {
	id, flowID, orbitID, source string
	g                           *compiled
	svc                         Services
	limits                      Limits
	history                     []llm.Message

	emitMu sync.Mutex
	emit   func(Event)

	steps atomic.Int64
	seq   atomic.Int64

	// red hides the values of secret variables in everything the run records
	// or streams; nil when the flow has no secret with a value.
	red *redactor
	// hold keeps the answer from streaming: it is released after the output
	// has been checked by content moderation (see Service.moderateOutput).
	hold bool

	mu       sync.Mutex
	usage    llm.Usage
	cost     int64
	unpriced bool
	answer   strings.Builder
	outputs  map[string]any
	streamed map[string]bool // answer node ids whose start was streamed
	newWaits []*newWait      // human steps that began waiting in this part of the run
	now      func() time.Time
}

func (r *runState) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *runState) send(e Event) {
	if r.emit == nil {
		return
	}
	if r.red != nil && e.Type == "node" {
		e.Node = r.red.event(e.Node)
	}
	r.emitMu.Lock()
	defer r.emitMu.Unlock()
	r.emit(e)
}

func (r *runState) addAnswer(s string) {
	if s == "" {
		return
	}
	r.mu.Lock()
	if r.red != nil {
		// A secret may arrive split over two chunks: text that might start
		// one waits until the next chunk shows what it is.
		if s = r.red.feed(s); s == "" {
			r.mu.Unlock()
			return
		}
	}
	r.answer.WriteString(s)
	hold := r.hold
	r.mu.Unlock()
	if !hold {
		r.send(Event{Type: "answer", Answer: s})
	}
}

// flushAnswer releases the answer text held back for redaction.
func (r *runState) flushAnswer() {
	if r.red == nil {
		return
	}
	r.mu.Lock()
	tail := r.red.flush()
	r.answer.WriteString(tail)
	hold := r.hold
	r.mu.Unlock()
	if tail != "" && !hold {
		r.send(Event{Type: "answer", Answer: tail})
	}
}

func (r *runState) charge(res *result) {
	if res == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.usage.InputTokens += res.usage.InputTokens
	r.usage.OutputTokens += res.usage.OutputTokens
	r.cost += res.cost
	if (res.usage.InputTokens > 0 || res.usage.OutputTokens > 0) && !res.priced {
		r.unpriced = true
	}
}

// exec is what a running node sees.
type exec struct {
	r         *runState
	n         *cnode
	sc        *scope
	iteration *int
}

func (x *exec) render(s string) string { return x.sc.render(s) }
func (x *exec) value(s string) any     { return x.sc.value(s) }

// edge states inside one scope run.
const (
	edgePending = iota
	edgeTaken
	edgeSkipped
)

type done struct {
	n      *cnode
	handle string
	err    error
}

// sched is the scheduling state of one scope run: the state of each edge,
// how many undecided inputs each node still has, and the nodes ready to
// start. At the top level it also holds the human steps waiting for a
// person; a paused run saves it and a resumed run starts from it.
type sched struct {
	r         *runState
	parent    string
	iteration *int
	state     map[*Edge]int
	pending   map[string]int
	ready     []*cnode
	// waits maps a human step waiting for a person to its wait id.
	waits map[string]string
	// fresh counts the waits that began in this part of the run: once there
	// is one, no new step starts; the running ones finish and the run pauses.
	fresh int
}

func (r *runState) newSched(parent string, iteration *int) *sched {
	s := &sched{r: r, parent: parent, iteration: iteration, state: map[*Edge]int{}, pending: map[string]int{}, waits: map[string]string{}}
	for _, n := range r.g.order {
		if n.Parent == parent {
			s.pending[n.ID] = len(n.in)
			if parent != "" && len(n.in) == 0 {
				s.ready = append(s.ready, n)
			}
		}
	}
	if parent == "" {
		s.ready = append(s.ready, r.g.start)
	}
	return s
}

// resolve decides the outgoing edges of a node that finished (or was
// skipped) and queues or skips the nodes behind them.
func (s *sched) resolve(n *cnode, handle string, skipped bool) {
	for _, e := range n.out {
		if !skipped && e.SourceHandle == handle {
			s.state[e] = edgeTaken
		} else {
			s.state[e] = edgeSkipped
		}
		t := s.r.g.nodes[e.Target]
		s.pending[t.ID]--
		if s.pending[t.ID] > 0 {
			continue
		}
		taken := false
		for _, in := range t.in {
			if s.state[in] == edgeTaken {
				taken = true
				break
			}
		}
		if taken {
			s.ready = append(s.ready, t)
		} else {
			s.r.skip(t, s.iteration)
			s.resolve(t, "", true)
		}
	}
}

// runScope runs the nodes of one scope: the top level (parent "") or one
// iteration of a loop. It returns when nothing more can run.
func (r *runState) runScope(ctx context.Context, parent string, sc *scope, iteration *int) error {
	return r.drive(ctx, r.newSched(parent, iteration), sc)
}

// drive starts ready nodes until nothing more can run. A ready human step
// does not run: it becomes a wait (r.waitFor), and from then on no new node
// starts; the nodes already running finish and drive returns with s.waits
// holding the steps that wait for a person.
func (r *runState) drive(ctx context.Context, s *sched, sc *scope) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	results := make(chan done)
	running := 0
	var firstErr error
	for {
		if firstErr == nil && ctx.Err() != nil {
			firstErr = ctx.Err()
		}
		if firstErr == nil {
			kept := s.ready[:0]
			for _, n := range s.ready {
				if _, ok := n.spec.(*humanNode); ok && s.parent == "" {
					s.waits[n.ID] = r.waitFor(n, sc)
					s.fresh++
					continue
				}
				kept = append(kept, n)
			}
			s.ready = kept
		}
		for firstErr == nil && s.fresh == 0 && len(s.ready) > 0 && running < r.limits.Parallel {
			n := s.ready[0]
			s.ready = s.ready[1:]
			running++
			go func() {
				h, err := r.runNode(ctx, n, sc, s.iteration)
				results <- done{n, h, err}
			}()
		}
		if running == 0 {
			break
		}
		d := <-results
		running--
		if d.err != nil {
			if firstErr == nil {
				firstErr = d.err
				cancel()
			}
			continue
		}
		if firstErr == nil {
			s.resolve(d.n, d.handle, false)
		}
	}
	return firstErr
}

func (r *runState) skip(n *cnode, iteration *int) {
	ev := &NodeEvent{ID: newID(), NodeID: n.ID, Type: n.Type, Title: n.Title, Parent: n.Parent, Iteration: iteration,
		Status: "skipped", StartedAt: time.Now(), Seq: r.seq.Add(1)}
	r.send(Event{Type: "node", Node: ev})
}

// runNode runs one node with its retries and error policy. It returns the
// handle to follow, or an error that stops the scope.
func (r *runState) runNode(ctx context.Context, n *cnode, sc *scope, iteration *int) (string, error) {
	retries, interval := 0, time.Second
	if n.Retry != nil {
		retries = clampInt(n.Retry.Max, 0, 5)
		interval = time.Duration(clampInt(n.Retry.IntervalMS, 100, 60000)) * time.Millisecond
	}
	x := &exec{r: r, n: n, sc: sc, iteration: iteration}
	for attempt := 1; ; attempt++ {
		if r.steps.Add(1) > int64(r.limits.MaxSteps) {
			return "", &NodeError{Node: n.ID, Title: n.Title, Code: "step_limit", Err: ErrStepLimit}
		}
		ev := &NodeEvent{ID: newID(), NodeID: n.ID, Type: n.Type, Title: n.Title, Parent: n.Parent, Iteration: iteration,
			Status: "running", Attempt: attempt, StartedAt: time.Now()}
		r.send(Event{Type: "node", Node: copyEvent(ev)})

		res, err := safeRun(ctx, n, x)
		r.charge(res)
		ev.MS = time.Since(ev.StartedAt).Milliseconds()
		if res != nil {
			ev.Inputs = clipMap(r.red.mapValue(res.inputs))
			ev.Logs = r.red.text(res.logs)
			ev.TokensIn, ev.TokensOut = res.usage.InputTokens, res.usage.OutputTokens
		}
		if err == nil {
			if res.outputs == nil {
				res.outputs = map[string]any{}
			}
			sc.set(n.ID, res.outputs)
			ev.Status, ev.Handle = "succeeded", res.handle
			ev.Outputs, ev.full = clipOut(r.red.mapValue(res.outputs))
			ev.Seq = r.seq.Add(1)
			r.send(Event{Type: "node", Node: ev})
			return res.handle, nil
		}
		ev.Error = r.red.text(errText(err))
		if ctx.Err() != nil {
			ev.Status, ev.Seq = "stopped", r.seq.Add(1)
			r.send(Event{Type: "node", Node: ev})
			return "", ctx.Err()
		}
		var limit *NodeError
		if errors.As(err, &limit) && limit.Code == "step_limit" {
			return "", err
		}
		if attempt <= retries {
			ev.Status, ev.Seq = "retrying", r.seq.Add(1)
			r.send(Event{Type: "node", Node: ev})
			select {
			case <-time.After(interval):
				continue
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		strategy := "fail"
		if n.OnError != nil && n.OnError.Strategy != "" {
			strategy = n.OnError.Strategy
		}
		ev.Status, ev.Seq = "failed", r.seq.Add(1)
		code := codeOf(err)
		switch strategy {
		case "default":
			out := map[string]any{}
			for k, v := range n.OnError.DefaultOutputs {
				out[k] = v
			}
			out["error"], out["error_code"] = errText(err), code
			sc.set(n.ID, out)
			ev.Outputs = clipMap(r.red.mapValue(out))
			r.send(Event{Type: "node", Node: ev})
			return "", nil
		case "branch":
			out := map[string]any{"error": errText(err), "error_code": code}
			sc.set(n.ID, out)
			ev.Outputs, ev.Handle = r.red.mapValue(out), "error"
			r.send(Event{Type: "node", Node: ev})
			return "error", nil
		}
		r.send(Event{Type: "node", Node: ev})
		return "", &NodeError{Node: n.ID, Title: n.Title, Code: code, Err: err}
	}
}

// safeRun turns a panic in a node into an error, so one bad node cannot take
// the server down.
func safeRun(ctx context.Context, n *cnode, x *exec) (res *result, err error) {
	defer func() {
		if p := recover(); p != nil {
			res, err = nil, fmt.Errorf("internal error in the node: %v", p)
		}
	}()
	return n.spec.run(ctx, x)
}

func copyEvent(e *NodeEvent) *NodeEvent {
	c := *e
	return &c
}

func clipMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	if v, ok := clip(m, 64<<10).(map[string]any); ok {
		return v
	}
	return m
}

func errText(err error) string {
	var ne *NodeError
	if errors.As(err, &ne) {
		return ne.Err.Error()
	}
	return err.Error()
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
