package flow

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Graph is a flow's nodes and the edges between them.
type Graph struct {
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
	Notes []Note `json:"notes"`
	// Env is the flow's environment variables (see env.go).
	Env []EnvVar `json:"env"`
}

// Point is a position on the canvas.
type Point struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// Size is the size of a loop container or a note.
type Size struct {
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// Node is one step of a flow.
type Node struct {
	ID       string          `json:"id"`
	Type     string          `json:"type"`
	Title    string          `json:"title"`
	Parent   string          `json:"parent,omitempty"`
	Position Point           `json:"position"`
	Size     *Size           `json:"size,omitempty"`
	Data     json.RawMessage `json:"data"`
	OnError  *ErrorPolicy    `json:"on_error,omitempty"`
	Retry    *Retry          `json:"retry,omitempty"`
}

// ErrorPolicy says what happens when a node fails.
type ErrorPolicy struct {
	// Strategy is fail (stop the run), default (use DefaultOutputs) or branch
	// (take the node's "error" handle).
	Strategy       string         `json:"strategy"`
	DefaultOutputs map[string]any `json:"default_outputs,omitempty"`
}

// Retry repeats a failed node before its error policy applies.
type Retry struct {
	Max        int `json:"max"`
	IntervalMS int `json:"interval_ms"`
}

// Edge connects a node's output handle to another node.
type Edge struct {
	ID           string `json:"id"`
	Source       string `json:"source"`
	SourceHandle string `json:"source_handle,omitempty"`
	Target       string `json:"target"`
}

// Note is a sticky note on the canvas; it does not run.
type Note struct {
	ID       string `json:"id"`
	Text     string `json:"text"`
	Color    string `json:"color,omitempty"`
	Position Point  `json:"position"`
	Size     Size   `json:"size"`
}

// Issue is a problem found when checking a graph. Errors stop runs and
// publishing; warnings are shown on the canvas.
type Issue struct {
	Severity string `json:"severity"` // error | warning
	Code     string `json:"code"`
	Node     string `json:"node,omitempty"`
	Field    string `json:"field,omitempty"`
	Ref      string `json:"ref,omitempty"`
	Message  string `json:"message"`
}

const (
	maxNodes     = 200
	maxEdges     = 400
	maxNotes     = 100
	maxGraphSize = 1 << 20
)

var nodeIDRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,39}$`)

// reserved ids cannot name nodes: they are the namespaces of references.
var reserved = map[string]bool{"sys": true, "env": true, "loop": true, "item": true, "index": true}

// cnode is a node ready to run.
type cnode struct {
	Node
	spec spec
	in   []*Edge
	out  []*Edge
	// ancestors are the nodes whose outputs this node may read.
	ancestors map[string]bool
}

// compiled is a checked graph with its edges indexed.
type compiled struct {
	kind   string
	nodes  map[string]*cnode
	order  []*cnode // as in the graph
	start  *cnode
	stream map[string]*streamPlan // llm node id -> answer it streams into
	env    map[string]EnvVar      // environment variables by name
}

// streamPlan lets an Answer node right after an LLM node stream the model's
// text as it arrives instead of waiting for the whole reply.
type streamPlan struct {
	answer *cnode
	prefix string // the answer's text before {{llm.text}}
	suffix string // and after it
}

type checker struct {
	issues []Issue
}

func (c *checker) err(code, node, field, msg string) {
	c.issues = append(c.issues, Issue{Severity: "error", Code: code, Node: node, Field: field, Message: msg})
}

func (c *checker) warn(code, node, field, msg string) {
	c.issues = append(c.issues, Issue{Severity: "warning", Code: code, Node: node, Field: field, Message: msg})
}

func (c *checker) required(node, field, value string) {
	if strings.TrimSpace(value) == "" {
		c.err("required", node, field, field+" is required")
	}
}

// HasErrors reports whether any issue blocks running.
func HasErrors(issues []Issue) bool {
	for _, i := range issues {
		if i.Severity == "error" {
			return true
		}
	}
	return false
}

// ParseGraph reads a graph from JSON and checks its size.
func ParseGraph(raw []byte) (*Graph, error) {
	if len(raw) > maxGraphSize {
		return nil, fmt.Errorf("the flow is larger than 1 MB")
	}
	var g Graph
	if err := json.Unmarshal(raw, &g); err != nil {
		return nil, fmt.Errorf("the flow is not valid JSON: %w", err)
	}
	if g.Nodes == nil {
		g.Nodes = []Node{}
	}
	if g.Edges == nil {
		g.Edges = []Edge{}
	}
	if g.Notes == nil {
		g.Notes = []Note{}
	}
	if g.Env == nil {
		g.Env = []EnvVar{}
	}
	return &g, nil
}

// Check validates a graph for a flow kind and returns its issues.
func Check(g *Graph, kind string) []Issue {
	_, issues := compile(g, kind)
	return issues
}

// compile checks a graph and indexes it. The compiled graph is nil when there
// are errors.
func compile(g *Graph, kind string) (*compiled, []Issue) {
	c := &checker{}
	cg := &compiled{kind: kind, nodes: map[string]*cnode{}, stream: map[string]*streamPlan{}, env: map[string]EnvVar{}}
	if err := validateEnv(g.Env); err != nil {
		c.err("bad_env", "", "env", err.Error())
	}
	for _, v := range g.Env {
		cg.env[v.Name] = v
	}
	if len(g.Nodes) > maxNodes {
		c.err("too_many_nodes", "", "", fmt.Sprintf("at most %d nodes", maxNodes))
	}
	if len(g.Edges) > maxEdges {
		c.err("too_many_edges", "", "", fmt.Sprintf("at most %d connections", maxEdges))
	}
	if len(g.Notes) > maxNotes {
		c.err("too_many_notes", "", "", fmt.Sprintf("at most %d notes", maxNotes))
	}
	for i := range g.Nodes {
		n := g.Nodes[i]
		switch {
		case !nodeIDRe.MatchString(n.ID) || reserved[n.ID]:
			c.err("bad_id", n.ID, "id", "a node id is letters, digits and _, up to 40 characters")
			continue
		case cg.nodes[n.ID] != nil:
			c.err("duplicate_id", n.ID, "id", "two nodes have the same id")
			continue
		}
		mk, ok := kinds[n.Type]
		if !ok {
			c.err("unknown_type", n.ID, "type", "unknown node type "+n.Type)
			continue
		}
		s := mk()
		if len(n.Data) > 0 && string(n.Data) != "null" {
			if err := json.Unmarshal(n.Data, s); err != nil {
				c.err("bad_data", n.ID, "data", "the node settings are not valid: "+err.Error())
				continue
			}
		}
		cn := &cnode{Node: n, spec: s}
		cg.nodes[n.ID] = cn
		cg.order = append(cg.order, cn)
	}

	// Parents: only loops hold nodes, and only one level deep.
	for _, n := range cg.order {
		if n.Parent == "" {
			continue
		}
		p := cg.nodes[n.Parent]
		switch {
		case p == nil:
			c.err("bad_parent", n.ID, "parent", "the node is inside a loop that does not exist")
		case p.Type != "loop":
			c.err("bad_parent", n.ID, "parent", "only a loop can hold nodes")
		case p.Parent != "":
			c.err("loop_nested", n.ID, "parent", "a loop cannot be inside another loop")
		case n.Type == "start" || n.Type == "end" || n.Type == "answer" || n.Type == "loop":
			c.err("not_in_loop", n.ID, "type", "this node cannot be inside a loop")
		}
	}

	// Start.
	for _, n := range cg.order {
		if n.Type == "start" && n.Parent == "" {
			if cg.start != nil {
				c.err("two_starts", n.ID, "", "a flow has exactly one start")
			} else {
				cg.start = n
			}
		}
	}
	if cg.start == nil {
		c.err("no_start", "", "", "add a Start node")
	}

	// Edges.
	seen := map[string]bool{}
	for i := range g.Edges {
		e := &g.Edges[i]
		s, t := cg.nodes[e.Source], cg.nodes[e.Target]
		key := e.Source + "\x00" + e.SourceHandle + "\x00" + e.Target
		switch {
		case s == nil || t == nil:
			c.err("bad_edge", e.Source, "", "a connection points to a node that does not exist")
			continue
		case e.Source == e.Target:
			c.err("bad_edge", e.Source, "", "a node cannot connect to itself")
			continue
		case s.Parent != t.Parent:
			c.err("cross_loop", e.Target, "", "connections cannot cross the border of a loop")
			continue
		case t.Type == "start":
			c.err("bad_edge", e.Target, "", "nothing can connect into Start")
			continue
		case seen[key]:
			continue
		}
		if !hasHandle(s, e.SourceHandle) {
			c.err("bad_handle", e.Source, "", "a connection leaves from an output the node does not have")
			continue
		}
		seen[key] = true
		s.out = append(s.out, e)
		t.in = append(t.in, e)
	}

	// No cycles: a flow runs forward; loops repeat through the Loop node.
	if cyc := findCycle(cg); cyc != "" {
		c.err("cycle", cyc, "", "the connections make a circle; use a Loop node to repeat steps")
	}

	// Ancestors and reachability.
	for _, n := range cg.order {
		n.ancestors = map[string]bool{}
		var walk func(x *cnode)
		walk = func(x *cnode) {
			for _, e := range x.in {
				p := cg.nodes[e.Source]
				if !n.ancestors[p.ID] {
					n.ancestors[p.ID] = true
					walk(p)
				}
			}
		}
		walk(n)
		if n.Parent != "" {
			loop := cg.nodes[n.Parent]
			if loop != nil && loop.Type == "loop" {
				n.ancestors[loop.ID] = true
				walk(loop)
			}
		}
	}
	if cg.start != nil {
		for _, n := range cg.order {
			if n.Parent == "" && n != cg.start && !n.ancestors[cg.start.ID] {
				c.warn("unreachable", n.ID, "", "the node is not connected to Start and will not run")
			}
		}
	}

	// Each node checks its own settings and references.
	for _, n := range cg.order {
		n.spec.check(c, n, cg)
		if r := n.Retry; r != nil {
			if r.Max < 0 || r.Max > 5 {
				c.warn("bad_range", n.ID, "retry.max", "retry.max must be between 0 and 5")
			}
			if r.Max > 0 && (r.IntervalMS < 100 || r.IntervalMS > 60000) {
				c.warn("bad_range", n.ID, "retry.interval_ms", "retry.interval_ms must be between 100 and 60000")
			}
		}
	}

	humans := 0
	for _, n := range cg.order {
		if n.Type == "human" {
			if humans++; humans == maxHumanSteps+1 {
				c.err("too_many_human", n.ID, "", fmt.Sprintf("a flow waits for a person in at most %d steps", maxHumanSteps))
			}
		}
	}

	switch kind {
	case "flow":
		ends := 0
		for _, n := range cg.order {
			switch n.Type {
			case "end":
				ends++
			case "answer":
				c.err("answer_in_flow", n.ID, "", "Answer works only in a chat flow; use End")
			}
		}
		if ends == 0 {
			c.warn("no_end", "", "", "add an End node to return a result")
		}
	case "chat":
		answers := 0
		for _, n := range cg.order {
			if n.Type == "answer" {
				answers++
			}
		}
		if answers == 0 {
			c.err("no_answer", "", "", "a chat flow needs an Answer node")
		}
	}

	planStreams(cg)
	sort.SliceStable(c.issues, func(i, j int) bool {
		return c.issues[i].Severity == "error" && c.issues[j].Severity != "error"
	})
	if HasErrors(c.issues) {
		return nil, c.issues
	}
	return cg, c.issues
}

func hasHandle(n *cnode, h string) bool {
	if h == "error" {
		return n.OnError != nil && n.OnError.Strategy == "branch"
	}
	for _, x := range n.spec.handles() {
		if x == h {
			return true
		}
	}
	return false
}

func findCycle(cg *compiled) string {
	state := map[string]int{}
	var visit func(n *cnode) string
	visit = func(n *cnode) string {
		state[n.ID] = 1
		for _, e := range n.out {
			t := cg.nodes[e.Target]
			switch state[t.ID] {
			case 1:
				return t.ID
			case 0:
				if id := visit(t); id != "" {
					return id
				}
			}
		}
		state[n.ID] = 2
		return ""
	}
	for _, n := range cg.order {
		if state[n.ID] == 0 {
			if id := visit(n); id != "" {
				return id
			}
		}
	}
	return ""
}

// checkRefs validates the references in a text field of node n.
func checkRefs(c *checker, n *cnode, cg *compiled, field, text string) {
	for _, r := range Refs(text) {
		ref := r.String()
		switch {
		case r.Node == "env":
			if _, ok := cg.env[r.Path[0]]; !ok {
				c.issues = append(c.issues, Issue{Severity: "warning", Code: "unknown_ref", Node: n.ID, Field: field, Ref: ref,
					Message: "there is no environment variable " + r.Path[0]})
			}
		case r.Node == "sys":
			if !sysVars[r.Path[0]] {
				c.issues = append(c.issues, Issue{Severity: "warning", Code: "unknown_ref", Node: n.ID, Field: field, Ref: ref,
					Message: "there is no system value " + r.Path[0]})
			} else if chatOnlySys[r.Path[0]] && cg.kind != "chat" {
				c.issues = append(c.issues, Issue{Severity: "warning", Code: "unknown_ref", Node: n.ID, Field: field, Ref: ref,
					Message: "sys." + r.Path[0] + " exists only in chat flows"})
			}
		case cg.nodes[r.Node] == nil:
			c.issues = append(c.issues, Issue{Severity: "error", Code: "missing_ref", Node: n.ID, Field: field, Ref: ref,
				Message: "the reference points to a node that does not exist"})
		case r.Node == n.ID:
			c.issues = append(c.issues, Issue{Severity: "error", Code: "self_ref", Node: n.ID, Field: field, Ref: ref,
				Message: "a node cannot read its own outputs"})
		case !n.ancestors[r.Node]:
			c.issues = append(c.issues, Issue{Severity: "error", Code: "not_ancestor", Node: n.ID, Field: field, Ref: ref,
				Message: "the referenced node does not run before this one"})
		default:
			src := cg.nodes[r.Node]
			if src.Type == "loop" && src.ID == n.Parent {
				if r.Path[0] != "item" && r.Path[0] != "index" {
					c.issues = append(c.issues, Issue{Severity: "warning", Code: "unknown_ref", Node: n.ID, Field: field, Ref: ref,
						Message: "inside a loop use .item or .index"})
				}
				continue
			}
			if outs := src.spec.outputs(src); outs != nil && !hasOutput(outs, r.Path[0]) && !errorOutput(src, r.Path[0]) {
				c.issues = append(c.issues, Issue{Severity: "warning", Code: "unknown_ref", Node: n.ID, Field: field, Ref: ref,
					Message: "the node has no output " + r.Path[0]})
			}
		}
	}
}

func hasOutput(outs []Output, name string) bool {
	for _, o := range outs {
		if o.Name == name {
			return true
		}
	}
	return false
}

func errorOutput(n *cnode, name string) bool {
	return n.OnError != nil && n.OnError.Strategy == "branch" && (name == "error" || name == "error_code")
}

// sysVars are the system values every run has (see SystemVariables).
var sysVars = map[string]bool{}

// chatOnlySys are the system values only chat flows have.
var chatOnlySys = map[string]bool{}

func init() {
	for _, v := range SystemVariables() {
		sysVars[v.Name] = true
		if v.ChatOnly {
			chatOnlySys[v.Name] = true
		}
	}
}

// planStreams finds Answer nodes that can stream an LLM node's text: the
// answer's only input is that LLM node, the model's failure stops the run,
// and the answer's text uses {{llm.text}}. Everything else the answer reads
// comes from the LLM node's ancestors, so it is ready before the model starts.
func planStreams(cg *compiled) {
	if cg.kind != "chat" {
		return
	}
	for _, a := range cg.order {
		an, ok := a.spec.(*answerNode)
		if !ok || a.Parent != "" || len(a.in) != 1 || a.in[0].SourceHandle != "" {
			continue
		}
		l := cg.nodes[a.in[0].Source]
		if l.Type != "llm" || (l.OnError != nil && l.OnError.Strategy != "" && l.OnError.Strategy != "fail") || (l.Retry != nil && l.Retry.Max > 0) {
			continue
		}
		if ln, ok := l.spec.(*llmNode); ok && ln.Output == "json" {
			continue
		}
		if cg.stream[l.ID] != nil {
			continue
		}
		loc := regexp.MustCompile(`\{\{\s*` + regexp.QuoteMeta(l.ID) + `\.text\s*\}\}`).FindStringIndex(an.Text)
		if loc == nil {
			continue
		}
		cg.stream[l.ID] = &streamPlan{answer: a, prefix: an.Text[:loc[0]], suffix: an.Text[loc[1]:]}
	}
}
