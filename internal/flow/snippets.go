package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"mercury/internal/identity"
)

// A snippet is a saved group of nodes with their inner connections and
// settings. It is inserted into a flow by the console, which gives the nodes
// fresh ids; the server stores, checks and lists snippets.

const (
	maxSnippets     = 200
	maxSnippetBytes = 512 << 10
)

// SnippetInput is a value the fragment reads from outside it: a reference
// {{node.output}} to a node that is not part of the fragment. Ref is
// "node.output"; the console lets the person map it to a variable of the
// flow the snippet goes into.
type SnippetInput struct {
	Ref   string `json:"ref"`
	Label string `json:"label"`
}

// SnippetOutput is a step at the end of the fragment (nothing inside the
// fragment connects on from it) and the values it publishes.
type SnippetOutput struct {
	Node    string   `json:"node"`
	Title   string   `json:"title"`
	Outputs []Output `json:"outputs"`
}

// Snippet is a saved fragment as the console sees it.
type Snippet struct {
	ID          string          `json:"id"`
	OrbitID     string          `json:"orbit_id"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Icon        string          `json:"icon"`
	Nodes       []Node          `json:"nodes"`
	Edges       []Edge          `json:"edges"`
	Inputs      []SnippetInput  `json:"inputs"`
	Outputs     []SnippetOutput `json:"outputs"`
	CreatedBy   string          `json:"created_by"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
}

// SnippetCreate saves a fragment. Inputs and outputs are found by the server.
type SnippetCreate struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
	Nodes       []Node `json:"nodes"`
	Edges       []Edge `json:"edges"`
	// Inputs may carry the labels the person gave; refs not found in the
	// fragment are dropped.
	Inputs []SnippetInput `json:"inputs,omitempty"`
}

// SnippetPatch renames a snippet or changes its description or icon.
type SnippetPatch struct {
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
	Icon        *string `json:"icon,omitempty"`
}

// fragmentIgnored are issues a fragment is allowed to have: they say "this is
// not a whole flow" (no Start or End, a reference to a step outside), or are a
// setting left to fill in (a provider or model: the ids are not carried in a
// file and differ between orbits). The flow's checklist shows them after the
// snippet is inserted.
var fragmentIgnored = map[string]bool{
	"missing_ref": true, "no_end": true, "no_answer": true, "answer_in_flow": true, "unreachable": true,
	"required": true,
}

// CheckFragment checks a group of nodes with the rules of a flow: known node
// types, valid settings, connections only between the included nodes, no
// circles, loops with their contents, size limits. A reference to a node
// outside the group is not an error (it becomes an input), and the group
// needs neither Start nor End. Only errors are returned.
func CheckFragment(g *Graph) []Issue {
	var issues []Issue
	for _, n := range g.Nodes {
		if n.Type == "start" {
			issues = append(issues, Issue{Severity: "error", Code: "start_in_snippet", Node: n.ID,
				Message: "a snippet cannot hold the Start node"})
		}
	}
	probe := &Graph{Nodes: append([]Node{}, g.Nodes...), Edges: append([]Edge{}, g.Edges...), Notes: []Note{}}
	// A stand-in Start feeds the first steps, so the checks that need one
	// (which steps run before which) work as in a flow.
	startID := "snippet_start"
	taken := map[string]bool{}
	hasIn := map[string]bool{}
	for _, n := range g.Nodes {
		taken[n.ID] = true
	}
	for _, e := range g.Edges {
		hasIn[e.Target] = true
	}
	for taken[startID] {
		startID += "_"
	}
	probe.Nodes = append(probe.Nodes, Node{ID: startID, Type: "start", Title: "Start", Data: json.RawMessage(`{}`)})
	for _, n := range g.Nodes {
		if n.Parent == "" && !hasIn[n.ID] && n.Type != "start" {
			probe.Edges = append(probe.Edges, Edge{ID: "snippet_edge_" + n.ID, Source: startID, Target: n.ID})
		}
	}
	for _, i := range Check(probe, "flow") {
		if i.Severity != "error" || fragmentIgnored[i.Code] {
			continue
		}
		if i.Node == startID {
			continue
		}
		issues = append(issues, i)
	}
	return issues
}

// nodeSpec builds the settings of a node, or nil for an unknown type or
// settings that do not parse.
func nodeSpec(n Node) spec {
	mk, ok := kinds[n.Type]
	if !ok {
		return nil
	}
	s := mk()
	if len(n.Data) > 0 && string(n.Data) != "null" {
		if json.Unmarshal(n.Data, s) != nil {
			return nil
		}
	}
	return s
}

// NodeOutputs lists the values a node publishes (nil when unknown).
func NodeOutputs(n Node) []Output {
	s := nodeSpec(n)
	if s == nil {
		return nil
	}
	return s.outputs(&cnode{Node: n, spec: s})
}

// stringsIn calls fn for every string in a decoded JSON value.
func stringsIn(v any, fn func(string)) {
	switch x := v.(type) {
	case string:
		fn(x)
	case []any:
		for _, e := range x {
			stringsIn(e, fn)
		}
	case map[string]any:
		for _, e := range x {
			stringsIn(e, fn)
		}
	}
}

// FragmentInputs finds the outside values a group of nodes reads: references
// {{node.output}} whose node is not in the group. System values (sys) and
// loop values (item, index) are not inputs. Each input appears once, in the
// order of first use.
func FragmentInputs(nodes []Node) []SnippetInput {
	inside := map[string]bool{}
	for _, n := range nodes {
		inside[n.ID] = true
	}
	seen := map[string]bool{}
	out := []SnippetInput{}
	for _, n := range nodes {
		var data any
		if len(n.Data) == 0 || json.Unmarshal(n.Data, &data) != nil {
			continue
		}
		stringsIn(data, func(s string) {
			for _, r := range Refs(s) {
				if inside[r.Node] || reserved[r.Node] {
					continue
				}
				key := r.Node + "." + r.Path[0]
				if !seen[key] {
					seen[key] = true
					out = append(out, SnippetInput{Ref: key, Label: key})
				}
			}
		})
	}
	return out
}

// FragmentOutputs lists the steps nothing inside the group connects on from.
func FragmentOutputs(nodes []Node, edges []Edge) []SnippetOutput {
	hasOut := map[string]bool{}
	for _, e := range edges {
		hasOut[e.Source] = true
	}
	out := []SnippetOutput{}
	for _, n := range nodes {
		if n.Parent != "" || hasOut[n.ID] {
			continue
		}
		outs := NodeOutputs(n)
		if outs == nil {
			outs = []Output{}
		}
		out = append(out, SnippetOutput{Node: n.ID, Title: n.Title, Outputs: outs})
	}
	return out
}

func cleanSnippetText(name, description, icon string) (string, string, string, error) {
	name, err := cleanName(name)
	if err != nil {
		return "", "", "", err
	}
	description = strings.TrimSpace(description)
	if utf8.RuneCountInString(description) > 500 {
		return "", "", "", validation("description", "too_long", "at most 500 characters")
	}
	icon = strings.TrimSpace(icon)
	if utf8.RuneCountInString(icon) > 8 {
		return "", "", "", validation("icon", "too_long", "one emoji")
	}
	return name, description, icon, nil
}

// PrepareSnippet checks a fragment and works out its inputs and outputs. It
// returns an *InvalidError when the fragment has errors.
func PrepareSnippet(in SnippetCreate) (*Snippet, error) {
	name, desc, icon, err := cleanSnippetText(in.Name, in.Description, in.Icon)
	if err != nil {
		return nil, err
	}
	if len(in.Nodes) == 0 {
		return nil, validation("nodes", "required", "a snippet needs at least one node")
	}
	if in.Edges == nil {
		in.Edges = []Edge{}
	}
	raw, _ := json.Marshal(Graph{Nodes: in.Nodes, Edges: in.Edges})
	if len(raw) > maxSnippetBytes {
		return nil, validation("nodes", "too_large", "the snippet is larger than 512 KB")
	}
	for i := range in.Nodes {
		if len(in.Nodes[i].Data) == 0 {
			in.Nodes[i].Data = json.RawMessage(`{}`)
		}
	}
	g := &Graph{Nodes: in.Nodes, Edges: in.Edges, Notes: []Note{}}
	if issues := CheckFragment(g); len(issues) > 0 {
		return nil, &InvalidError{Issues: issues}
	}
	inputs := FragmentInputs(in.Nodes)
	labels := map[string]string{}
	for _, i := range in.Inputs {
		if l := strings.TrimSpace(i.Label); l != "" && utf8.RuneCountInString(l) <= 80 {
			labels[i.Ref] = l
		}
	}
	for i := range inputs {
		if l, ok := labels[inputs[i].Ref]; ok {
			inputs[i].Label = l
		}
	}
	return &Snippet{Name: name, Description: desc, Icon: icon, Nodes: in.Nodes, Edges: in.Edges,
		Inputs: inputs, Outputs: FragmentOutputs(in.Nodes, in.Edges)}, nil
}

const snippetColumns = `id, orbit_id, name, description, icon, nodes_json, edges_json, inputs_json, outputs_json, created_by, created_at, updated_at`

type rowScanner interface{ Scan(dest ...any) error }

func scanSnippet(r rowScanner) (*Snippet, error) {
	var s Snippet
	var nodes, edges, inputs, outputs string
	var created, updated int64
	if err := r.Scan(&s.ID, &s.OrbitID, &s.Name, &s.Description, &s.Icon, &nodes, &edges, &inputs, &outputs,
		&s.CreatedBy, &created, &updated); err != nil {
		return nil, err
	}
	s.Nodes, s.Edges, s.Inputs, s.Outputs = []Node{}, []Edge{}, []SnippetInput{}, []SnippetOutput{}
	_ = json.Unmarshal([]byte(nodes), &s.Nodes)
	_ = json.Unmarshal([]byte(edges), &s.Edges)
	_ = json.Unmarshal([]byte(inputs), &s.Inputs)
	_ = json.Unmarshal([]byte(outputs), &s.Outputs)
	s.CreatedAt, s.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
	return &s, nil
}

// Snippets lists an orbit's snippets, most recently changed first.
func (s *Service) Snippets(ctx context.Context, orbitID, actor string) ([]Snippet, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+snippetColumns+` FROM flow_snippets WHERE orbit_id = ? ORDER BY updated_at DESC LIMIT ?`,
		orbitID, maxSnippets)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Snippet{}
	for rows.Next() {
		sn, err := scanSnippet(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *sn)
	}
	return out, rows.Err()
}

// Snippet returns one snippet.
func (s *Service) Snippet(ctx context.Context, orbitID, actor, id string) (*Snippet, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	return s.snippet(ctx, orbitID, id)
}

func (s *Service) snippet(ctx context.Context, orbitID, id string) (*Snippet, error) {
	sn, err := scanSnippet(s.db.R.QueryRowContext(ctx, `SELECT `+snippetColumns+` FROM flow_snippets WHERE id = ? AND orbit_id = ?`, id, orbitID))
	return sn, notFound(err)
}

// CreateSnippet checks and stores a fragment.
func (s *Service) CreateSnippet(ctx context.Context, orbitID, actor string, in SnippetCreate) (*Snippet, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	sn, err := PrepareSnippet(in)
	if err != nil {
		return nil, err
	}
	return s.insertSnippet(ctx, orbitID, actor, sn)
}

func (s *Service) insertSnippet(ctx context.Context, orbitID, actor string, sn *Snippet) (*Snippet, error) {
	var n int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM flow_snippets WHERE orbit_id = ?`, orbitID).Scan(&n); err != nil {
		return nil, err
	}
	if n >= maxSnippets {
		return nil, validation("snippets", "too_many", fmt.Sprintf("an orbit keeps at most %d snippets", maxSnippets))
	}
	nodes, _ := json.Marshal(sn.Nodes)
	edges, _ := json.Marshal(sn.Edges)
	inputs, _ := json.Marshal(sn.Inputs)
	outputs, _ := json.Marshal(sn.Outputs)
	id, now := newID(), s.now().UnixMilli()
	if _, err := s.db.W.ExecContext(ctx, `INSERT INTO flow_snippets (`+snippetColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, orbitID, sn.Name, sn.Description, sn.Icon, string(nodes), string(edges), string(inputs), string(outputs), actor, now, now); err != nil {
		return nil, err
	}
	return s.snippet(ctx, orbitID, id)
}

// UpdateSnippet renames a snippet or changes its description or icon.
func (s *Service) UpdateSnippet(ctx context.Context, orbitID, actor, id string, in SnippetPatch) (*Snippet, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	cur, err := s.snippet(ctx, orbitID, id)
	if err != nil {
		return nil, err
	}
	name, desc, icon := cur.Name, cur.Description, cur.Icon
	if in.Name != nil {
		name = *in.Name
	}
	if in.Description != nil {
		desc = *in.Description
	}
	if in.Icon != nil {
		icon = *in.Icon
	}
	if name, desc, icon, err = cleanSnippetText(name, desc, icon); err != nil {
		return nil, err
	}
	if _, err := s.db.W.ExecContext(ctx, `UPDATE flow_snippets SET name = ?, description = ?, icon = ?, updated_at = ? WHERE id = ? AND orbit_id = ?`,
		name, desc, icon, s.now().UnixMilli(), id, orbitID); err != nil {
		return nil, err
	}
	return s.snippet(ctx, orbitID, id)
}

// DuplicateSnippet stores a copy named "<name> (copy)".
func (s *Service) DuplicateSnippet(ctx context.Context, orbitID, actor, id string) (*Snippet, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	cur, err := s.snippet(ctx, orbitID, id)
	if err != nil {
		return nil, err
	}
	cp := *cur
	if r := []rune(cp.Name); len(r) > 73 {
		cp.Name = string(r[:73])
	}
	cp.Name += " (copy)"
	return s.insertSnippet(ctx, orbitID, actor, &cp)
}

// DeleteSnippet removes a snippet. Flows that used it keep their nodes.
func (s *Service) DeleteSnippet(ctx context.Context, orbitID, actor, id string) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return err
	}
	res, err := s.db.W.ExecContext(ctx, `DELETE FROM flow_snippets WHERE id = ? AND orbit_id = ?`, id, orbitID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return identity.ErrNotFound
	}
	return nil
}
