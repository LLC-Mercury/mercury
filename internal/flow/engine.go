package flow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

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
}

// Services are what nodes need from the rest of Mercury.
type Services interface {
	Generate(ctx context.Context, c GenerateCall) (*GenerateResult, error)
	Agent(ctx context.Context, c AgentCall) (*AgentResult, error)
	Search(ctx context.Context, orbitID string, libraries []string, query string, topK int, minScore float64) ([]Passage, error)
	Tool(ctx context.Context, orbitID, connectorID, tool string, args map[string]any) (text string, failed bool, err error)
	HTTP(staticHost bool) HTTPDoer
	Code(ctx context.Context, code string, input map[string]any, timeout time.Duration) (map[string]any, string, error)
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

	mu       sync.Mutex
	usage    llm.Usage
	cost     int64
	unpriced bool
	answer   strings.Builder
	outputs  map[string]any
	streamed map[string]bool // answer node ids whose start was streamed
}

func (r *runState) send(e Event) {
	if r.emit == nil {
		return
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
	r.answer.WriteString(s)
	r.mu.Unlock()
	r.send(Event{Type: "answer", Answer: s})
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

// runScope runs the nodes of one scope: the top level (parent "") or one
// iteration of a loop. It returns when nothing more can run.
func (r *runState) runScope(ctx context.Context, parent string, sc *scope, iteration *int) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var members []*cnode
	for _, n := range r.g.order {
		if n.Parent == parent {
			members = append(members, n)
		}
	}
	state := map[*Edge]int{}
	waiting := map[string]int{}
	for _, n := range members {
		waiting[n.ID] = len(n.in)
	}
	var ready []*cnode
	if parent == "" {
		ready = append(ready, r.g.start)
	} else {
		for _, n := range members {
			if len(n.in) == 0 {
				ready = append(ready, n)
			}
		}
	}

	var resolve func(n *cnode, handle string, skipped bool)
	resolve = func(n *cnode, handle string, skipped bool) {
		for _, e := range n.out {
			if !skipped && e.SourceHandle == handle {
				state[e] = edgeTaken
			} else {
				state[e] = edgeSkipped
			}
			t := r.g.nodes[e.Target]
			waiting[t.ID]--
			if waiting[t.ID] > 0 {
				continue
			}
			taken := false
			for _, in := range t.in {
				if state[in] == edgeTaken {
					taken = true
					break
				}
			}
			if taken {
				ready = append(ready, t)
			} else {
				r.skip(t, iteration)
				resolve(t, "", true)
			}
		}
	}

	results := make(chan done)
	running := 0
	var firstErr error
	for {
		if firstErr == nil && ctx.Err() != nil {
			firstErr = ctx.Err()
		}
		for firstErr == nil && len(ready) > 0 && running < r.limits.Parallel {
			n := ready[0]
			ready = ready[1:]
			running++
			go func() {
				h, err := r.runNode(ctx, n, sc, iteration)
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
			resolve(d.n, d.handle, false)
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
			ev.Inputs = clipMap(res.inputs)
			ev.Logs = res.logs
			ev.TokensIn, ev.TokensOut = res.usage.InputTokens, res.usage.OutputTokens
		}
		if err == nil {
			if res.outputs == nil {
				res.outputs = map[string]any{}
			}
			sc.set(n.ID, res.outputs)
			ev.Status, ev.Outputs, ev.Handle = "succeeded", clipMap(res.outputs), res.handle
			ev.Seq = r.seq.Add(1)
			r.send(Event{Type: "node", Node: ev})
			return res.handle, nil
		}
		ev.Error = errText(err)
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
			ev.Outputs = clipMap(out)
			r.send(Event{Type: "node", Node: ev})
			return "", nil
		case "branch":
			out := map[string]any{"error": errText(err), "error_code": code}
			sc.set(n.ID, out)
			ev.Outputs, ev.Handle = out, "error"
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
