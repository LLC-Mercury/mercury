package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"mercury/internal/connector"
	"mercury/internal/egress"
	"mercury/internal/flow"
	"mercury/internal/identity"
	"mercury/internal/secrets"
	"mercury/internal/store"
)

type ownerRoles struct{}

func (ownerRoles) Role(context.Context, string, string) (string, error) {
	return identity.RoleOwner, nil
}

// flowEnv wires real flows and connectors the way main does.
type flowEnv struct {
	db    *store.DB
	flows *flow.Service
	conns *connector.Service
}

func newFlowEnv(t *testing.T) *flowEnv {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.W.Exec(`INSERT INTO orbits(id, name, created_at) VALUES ('o1', 'Orbit', 0)`); err != nil {
		t.Fatal(err)
	}
	keys, err := secrets.NewKeyring(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	runner := &flowRunner{}
	client := egress.NewClient(egress.Options{})
	conns := connector.New(db, keys, ownerRoles{}, client, connector.Options{Public: client, Flows: runner})
	t.Cleanup(conns.Close)
	flows := flow.New(db, ownerRoles{}, &flowServices{connectors: conns}, flow.Options{})
	runner.flows = flows
	return &flowEnv{db: db, flows: flows, conns: conns}
}

func node(id, typ string, data any) map[string]any {
	return map[string]any{"id": id, "type": typ, "title": id, "position": map[string]int{}, "data": data}
}

func chain(nodes ...map[string]any) json.RawMessage {
	var edges []any
	for i := 1; i < len(nodes); i++ {
		edges = append(edges, map[string]any{"id": "e" + nodes[i]["id"].(string), "source": nodes[i-1]["id"], "target": nodes[i]["id"]})
	}
	raw, _ := json.Marshal(map[string]any{"nodes": nodes, "edges": edges})
	return raw
}

func nameInput(extra ...map[string]any) map[string]any {
	inputs := []any{map[string]any{"name": "name", "label": "Name", "type": "text", "required": true}}
	for _, e := range extra {
		inputs = append(inputs, e)
	}
	return map[string]any{"inputs": inputs}
}

// publish saves a graph into the flow and publishes it.
func (e *flowEnv) publish(t *testing.T, id string, graph json.RawMessage) {
	t.Helper()
	ctx := context.Background()
	f, err := e.flows.Get(ctx, "o1", "u1", id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.flows.Save(ctx, "o1", "u1", id, flow.SaveInput{Graph: graph, Revision: f.Revision}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.flows.Publish(ctx, "o1", "u1", id, ""); err != nil {
		t.Fatalf("publish: %v", err)
	}
}

func (e *flowEnv) create(t *testing.T, name, kind string) string {
	t.Helper()
	f, err := e.flows.Create(context.Background(), "o1", "u1", flow.CreateInput{Name: name, Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	return f.ID
}

func greeter(extra ...map[string]any) json.RawMessage {
	return chain(
		node("start", "start", nameInput(extra...)),
		node("tpl", "template", map[string]any{"template": "Hi, {{ start.name }}!"}),
		node("end", "end", map[string]any{"outputs": []any{map[string]any{"name": "greeting", "value": "{{tpl.text}}"}}}),
	)
}

func callTool(connectorID, tool string) json.RawMessage {
	return chain(
		node("start", "start", nameInput()),
		node("call", "tool", map[string]any{"connector": connectorID, "tool": tool,
			"arguments": []any{map[string]any{"name": "name", "value": "{{start.name}}"}}}),
		node("end", "end", map[string]any{"outputs": []any{map[string]any{"name": "reply", "value": "{{call.text}}"}}}),
	)
}

func TestFlowAsTool(t *testing.T) {
	e := newFlowEnv(t)
	ctx := context.Background()

	// A flow must be published before it can be a tool.
	g := e.create(t, "Greeter", "flow")
	if _, err := e.conns.Create(ctx, "o1", "u1", connector.Input{Kind: connector.KindFlow, FlowID: g}); err == nil ||
		!strings.Contains(err.Error(), "flow_not_published") {
		t.Fatalf("unpublished: %v", err)
	}
	e.publish(t, g, greeter())
	cg, err := e.conns.Create(ctx, "o1", "u1", connector.Input{Kind: connector.KindFlow, FlowID: g})
	if err != nil {
		t.Fatal(err)
	}
	if cg.Name != "Greeter" || len(cg.Tools) != 1 || cg.Tools[0].Name != "greeter" ||
		!strings.Contains(string(cg.Tools[0].Schema), `"required":["name"]`) {
		t.Fatalf("connector: %+v", cg)
	}
	tools, err := e.conns.Bind(ctx, "o1", []connector.Ref{{Connector: cg.ID}})
	if err != nil || len(tools) != 1 {
		t.Fatalf("bind: %v %d", err, len(tools))
	}
	out, err := tools[0].Run(ctx, json.RawMessage(`{"name":"Ann"}`))
	if err != nil || out.Text != `{"greeting":"Hi, Ann!"}` {
		t.Fatalf("run: %+v %v", out, err)
	}
	var source, endUser string
	if err := e.db.R.QueryRow(`SELECT source, end_user FROM flow_runs WHERE flow_id = ?`, g).Scan(&source, &endUser); err != nil ||
		source != "agent" || endUser != "agent:"+cg.ID {
		t.Fatalf("run log: %v %q %q", err, source, endUser)
	}
	// Missing arguments are a tool failure, not a crash.
	res, err := e.conns.Try(ctx, "o1", "u1", cg.ID, "greeter", json.RawMessage(`{}`))
	if err != nil || !res.IsError || !strings.Contains(res.Text, "argument name: required") {
		t.Fatalf("missing argument: %+v %v", res, err)
	}

	// Republishing changes the tool's arguments without a refresh.
	e.publish(t, g, greeter(map[string]any{"name": "polite", "label": "Polite", "type": "checkbox"}))
	tools, _ = e.conns.Bind(ctx, "o1", []connector.Ref{{Connector: cg.ID}})
	if len(tools) != 1 || !strings.Contains(string(tools[0].Parameters), `"polite":{"description":"Polite","type":"boolean"}`) {
		t.Fatalf("after republishing: %+v", tools)
	}

	// A flow step calls the flow tool: a flow inside a flow.
	r := e.create(t, "Relay", "flow")
	e.publish(t, r, callTool(cg.ID, "greeter"))
	cr, err := e.conns.Create(ctx, "o1", "u1", connector.Input{Kind: connector.KindFlow, FlowID: r})
	if err != nil {
		t.Fatal(err)
	}
	res, err = e.conns.Try(ctx, "o1", "u1", cr.ID, "relay", json.RawMessage(`{"name":"Bo"}`))
	if err != nil || res.IsError || !strings.Contains(res.Text, `Hi, Bo!`) {
		t.Fatalf("nested: %+v %v", res, err)
	}

	// Chat flows are refused.
	c := e.create(t, "Chatty", "chat")
	if _, err := e.conns.Create(ctx, "o1", "u1", connector.Input{Kind: connector.KindFlow, FlowID: c}); err == nil ||
		!strings.Contains(err.Error(), "flow_kind") {
		t.Fatalf("chat flow: %v", err)
	}

	// A flow that waits for a person cannot be a tool.
	h := e.create(t, "Approval", "flow")
	e.publish(t, h, chain(
		node("start", "start", nameInput()),
		node("ask", "human", map[string]any{"fields": []any{map[string]any{"name": "ok", "type": "checkbox"}}}),
	))
	if _, err := e.conns.Create(ctx, "o1", "u1", connector.Input{Kind: connector.KindFlow, FlowID: h}); err == nil ||
		!strings.Contains(err.Error(), "flow_waits_for_person") {
		t.Fatalf("human flow: %v", err)
	}

	// Deleting the flow leaves a tool that says so.
	if err := e.flows.Delete(ctx, "o1", "u1", g); err != nil {
		t.Fatal(err)
	}
	res, err = e.conns.Try(ctx, "o1", "u1", cg.ID, "greeter", json.RawMessage(`{"name":"Ann"}`))
	if err != nil || !res.IsError || res.Text != "flow_deleted: the flow was deleted" {
		t.Fatalf("deleted: %+v %v", res, err)
	}
	res, err = e.conns.Try(ctx, "o1", "u1", cr.ID, "relay", json.RawMessage(`{"name":"Bo"}`))
	if err != nil || !res.IsError || !strings.Contains(res.Text, "the flow was deleted") {
		t.Fatalf("relay to a deleted flow: %+v %v", res, err)
	}
}

func TestFlowToolRecursion(t *testing.T) {
	e := newFlowEnv(t)
	ctx := context.Background()
	l := e.create(t, "Loop", "flow")
	e.publish(t, l, greeter())
	cl, err := e.conns.Create(ctx, "o1", "u1", connector.Input{Kind: connector.KindFlow, FlowID: l})
	if err != nil {
		t.Fatal(err)
	}
	// The flow now calls itself through its own tool.
	e.publish(t, l, callTool(cl.ID, "loop"))
	res, err := e.conns.Try(ctx, "o1", "u1", cl.ID, "loop", json.RawMessage(`{"name":"Ann"}`))
	if err != nil || !res.IsError || !strings.Contains(res.Text, "more than 3 levels deep") || strings.Count(res.Text, "flow_") != 1 {
		t.Fatalf("recursion: %+v %v", res, err)
	}
	var runs int
	e.db.R.QueryRow(`SELECT COUNT(*) FROM flow_runs WHERE flow_id = ? AND source = 'agent' AND status = 'failed'`, l).Scan(&runs)
	if runs != connector.MaxFlowDepth {
		t.Fatalf("runs = %d, want %d", runs, connector.MaxFlowDepth)
	}
	if n := e.flows.Active.Load(); n != 0 {
		t.Fatalf("runs still active: %d", n)
	}
}

// A flow tool whose flow got a human step after the tool was checked fails,
// and its run does not stay waiting for a person nobody asked.
func TestFlowToolThatWaitsIsStopped(t *testing.T) {
	e := newFlowEnv(t)
	ctx := context.Background()
	h := e.create(t, "Approval", "flow")
	e.publish(t, h, chain(
		node("start", "start", nameInput()),
		node("ask", "human", map[string]any{"fields": []any{map[string]any{"name": "ok", "type": "checkbox"}}}),
	))
	_, err := (&flowRunner{flows: e.flows}).Run(ctx, "o1", h, "agent:c1", map[string]any{"name": "Ann"})
	var f *connector.Failure
	if !errors.As(err, &f) || f.Code != "flow_waits_for_person" {
		t.Fatalf("run: %v", err)
	}
	var status string
	var open int
	e.db.R.QueryRow(`SELECT status FROM flow_runs WHERE flow_id = ?`, h).Scan(&status)
	e.db.R.QueryRow(`SELECT COUNT(*) FROM flow_waits WHERE flow_id = ? AND status = 'waiting'`, h).Scan(&open)
	if status != "stopped" || open != 0 {
		t.Fatalf("run %s, open waits %d", status, open)
	}
}
