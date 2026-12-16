package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"mercury/internal/identity"
)

// StepInput runs one node of the draft on its own. Values are the outputs of
// the nodes it references, by node id: {"start": {"text": "hi"}}. The "sys"
// entry may carry sys.* values; a loop's id holds {"item", "index"} for the
// steps inside that loop.
type StepInput struct {
	Values map[string]map[string]any `json:"values"`
	Query  string                    `json:"query"`
}

// StepResult is what one node did when run alone.
type StepResult struct {
	NodeID    string         `json:"node_id"`
	Type      string         `json:"node_type"`
	Title     string         `json:"title"`
	Status    string         `json:"status"` // succeeded | failed | stopped
	Inputs    map[string]any `json:"inputs,omitempty"`
	Outputs   map[string]any `json:"outputs,omitempty"`
	Logs      string         `json:"logs,omitempty"`
	Handle    string         `json:"handle,omitempty"`
	Error     string         `json:"error,omitempty"`
	ErrorCode string         `json:"error_code,omitempty"`
	TokensIn  int            `json:"tokens_in,omitempty"`
	TokensOut int            `json:"tokens_out,omitempty"`
	Cost      *float64       `json:"cost,omitempty"`
	ElapsedMS int64          `json:"elapsed_ms"`
}

// stepRefused types that cannot run alone: they only mean something inside a
// whole run.
var stepRefused = map[string]string{
	"start": "Start only passes the run's inputs on; change the values the other steps read instead",
	"end":   "End only collects the result of a whole run",
	"human": "a step that waits for a person needs a whole run",
	"loop":  "a loop runs its steps inside; run one of the steps in it instead",
}

// maxStepValues bounds what a client can hand to one step.
const maxStepValues = 1 << 20

// RunStep runs one node of the flow's draft with the given values. It
// is a debugging aid: nothing is saved but the model and tool usage the node
// itself accounts for, the same as in a test run.
func (s *Service) RunStep(ctx context.Context, orbitID, actor, id, nodeID string, in StepInput) (*StepResult, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	f, err := s.get(ctx, orbitID, id)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(in.Values)
	if len(raw) > maxStepValues {
		return nil, validation("values", "too_long", "the values are too large")
	}
	cg, issues := compile(f.Graph, f.Kind)
	if cg == nil {
		return nil, &InvalidError{Issues: issues}
	}
	n := cg.nodes[nodeID]
	if n == nil {
		return nil, identity.ErrNotFound
	}
	if why, no := stepRefused[n.Type]; no {
		return nil, &StepRefusedError{Type: n.Type, Reason: why}
	}

	select {
	case s.sem <- struct{}{}:
	default:
		return nil, ErrBusy
	}
	defer func() { <-s.sem }()

	started := s.now()
	runID := newID()
	limits := DefaultLimits
	rs := &runState{id: runID, flowID: id, orbitID: orbitID, source: "console", g: cg, svc: s.svc, limits: limits,
		streamed: map[string]bool{}, now: s.now}
	var last *NodeEvent
	rs.emit = func(e Event) {
		if e.Type == "node" && e.Node.NodeID == nodeID && e.Node.Status != "running" {
			last = copyEvent(e.Node)
		}
	}
	root := newScope(nil)
	sys := sysInput{runID: runID, flowID: id, source: "console", user: actor, query: in.Query, appVersion: "draft", started: started, dialogue: 1}.values()
	for k, v := range in.Values["sys"] {
		sys[k] = v
	}
	root.set("sys", sys)
	env, secretVals, err := s.openEnv(ctx, orbitID, id, f.Graph.Env)
	if err != nil {
		return nil, validation("env", "unreadable", err.Error())
	}
	root.set("env", env)
	rs.red = newRedactor(secretVals)
	for k, v := range in.Values {
		if k != "sys" && k != "env" {
			root.set(k, v)
		}
	}

	// The step shows its own error: no retries, no fallback to defaults.
	alone := *n
	alone.OnError, alone.Retry = nil, nil
	s.Active.Add(1)
	defer s.Active.Add(-1)
	runCtx, cancel := context.WithTimeout(ctx, limits.Timeout)
	defer cancel()
	var iteration *int
	if n.Parent != "" {
		zero := 0
		iteration = &zero
	}
	_, runErr := rs.runNode(runCtx, &alone, root, iteration)

	res := &StepResult{NodeID: n.ID, Type: n.Type, Title: n.Title, Status: "succeeded", ElapsedMS: s.now().Sub(started).Milliseconds()}
	if last != nil {
		res.Inputs, res.Outputs, res.Logs, res.Handle = last.Inputs, last.Outputs, last.Logs, last.Handle
		res.TokensIn, res.TokensOut, res.ElapsedMS = last.TokensIn, last.TokensOut, last.MS
	}
	if !rs.unpriced && (rs.cost > 0 || rs.usage.InputTokens+rs.usage.OutputTokens > 0) {
		c := float64(rs.cost) / 1e6
		res.Cost = &c
	}
	if runErr != nil {
		res.Status = "failed"
		if ctx.Err() != nil {
			res.Status = "stopped"
		}
		res.Error, res.ErrorCode = errText(runErr), codeOf(runErr)
		var ne *NodeError
		if errors.As(runErr, &ne) {
			res.ErrorCode = ne.Code
		}
		if last != nil && last.Error != "" {
			res.Error = last.Error
		}
	}
	if res.Outputs == nil && res.Status == "succeeded" {
		res.Outputs = map[string]any{}
	}
	return res, nil
}

// StepRefusedError means the node cannot run alone.
type StepRefusedError struct{ Type, Reason string }

func (e *StepRefusedError) Error() string {
	return fmt.Sprintf("a %q step cannot run alone: %s", e.Type, e.Reason)
}

// ErrorCode is the stable code for the API.
func (e *StepRefusedError) ErrorCode() string { return "step_not_runnable" }

// Version is one published version with its graph.
type Version struct {
	VersionInfo
	Graph *Graph `json:"graph"`
}

// Version reads one published version, for comparing it with another or
// with the draft.
func (s *Service) Version(ctx context.Context, orbitID, actor, id, versionID string) (*Version, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if _, err := s.get(ctx, orbitID, id); err != nil {
		return nil, err
	}
	var v Version
	var raw string
	var at int64
	err := s.db.R.QueryRowContext(ctx, `SELECT id, number, notes, published_at, published_by, graph_json FROM flow_versions
		WHERE id = ? AND flow_id = ?`, versionID, id).Scan(&v.ID, &v.Number, &v.Notes, &at, &v.PublishedBy, &raw)
	if err != nil {
		return nil, notFound(err)
	}
	v.PublishedAt = time.UnixMilli(at)
	if v.Graph, err = ParseGraph([]byte(raw)); err != nil {
		return nil, err
	}
	v.Graph = v.Graph.Masked()
	return &v, nil
}
