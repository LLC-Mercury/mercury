package flow

import (
	"context"
	"sync"
	"testing"

	"mercury/internal/identity"
)

type testConsoleKey struct{}

// testOrigin marks contexts the way the host marks console requests.
func testOrigin() Origin {
	return Origin{
		Of: func(ctx context.Context) string {
			if v, _ := ctx.Value(testConsoleKey{}).(bool); v {
				return "console"
			}
			return ""
		},
		Restore: func(ctx context.Context, origin string) context.Context {
			if origin == "console" {
				return context.WithValue(ctx, testConsoleKey{}, true)
			}
			return ctx
		},
	}
}

func asConsole(ctx context.Context) context.Context {
	return context.WithValue(ctx, testConsoleKey{}, true)
}

// markSvc records whether each tool call ran in a console-marked context, which
// is what lets a debug plugin bind.
type markSvc struct {
	*fakeServices
	mu    sync.Mutex
	marks []bool
}

func (m *markSvc) Tool(ctx context.Context, orbitID, connector, tool string, args map[string]any) (string, bool, error) {
	v, _ := ctx.Value(testConsoleKey{}).(bool)
	m.mu.Lock()
	m.marks = append(m.marks, v)
	m.mu.Unlock()
	return m.fakeServices.Tool(ctx, orbitID, connector, tool, args)
}

func (m *markSvc) last(t *testing.T) bool {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.marks) == 0 {
		t.Fatal("the tool never ran")
	}
	return m.marks[len(m.marks)-1]
}

// start → review (a person) → a tool → end.
func toolAfterReview() *Graph {
	return &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			humanStep("review", humanNode{Title: "Review", Message: "Go on?", Fields: []InputField{{Name: "ok", Label: "OK", Type: "checkbox"}},
				SubmitLabel: "Send", TimeoutHours: 72, OnTimeout: "fail"}),
			node("tool", "tool", toolNode{Connector: "c1", Tool: "echo"}),
			node("end", "end", endNode{}),
		},
		Edges: []Edge{edge("start", "", "review"), edge("review", "", "tool"), edge("tool", "", "end")},
	}
}

func originOf(t *testing.T, s *Service, runID string) string {
	t.Helper()
	var o string
	if err := s.db.R.QueryRow(`SELECT origin FROM flow_runs WHERE id = ?`, runID).Scan(&o); err != nil {
		t.Fatal(err)
	}
	return o
}

// A run started from the console keeps the console mark when it goes on after a
// wait, also in another process; runs of every other origin never get it.
func TestConsoleMarkSurvivesAWait(t *testing.T) {
	s, f, db := setupWith(t, Options{Origin: testOrigin()})
	marks := &markSvc{fakeServices: f}
	s.svc = marks
	ctx := context.Background()
	id := create(t, s, "flow", toolAfterReview())
	if _, err := s.Publish(ctx, "o1", "ed", id, ""); err != nil {
		t.Fatal(err)
	}
	// A second process on the same database (a worker): it has no request either.
	worker := New(db, roles{"ed": identity.RoleEditor, "vw": identity.RoleViewer}, marks, Options{Origin: testOrigin()})

	answer := func(res *RunResult, by *Service) {
		t.Helper()
		if res.Status != "waiting" || len(res.Waits) != 1 {
			t.Fatalf("result %+v", res)
		}
		if err := by.AnswerByToken(ctx, tokenOf(t, res.Waits[0]), map[string]any{"ok": true}); err != nil {
			t.Fatal(err)
		}
		by.bg.Wait()
		if got := runStatus(t, db, res.RunID); got != "succeeded" {
			t.Fatalf("run status %s", got)
		}
	}

	// From the console: the mark is stored and comes back, in this process and in a worker.
	for name, by := range map[string]*Service{"same process": s, "worker": worker} {
		res, err := s.Run(asConsole(ctx), "o1", "vw", id, RunInput{}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := originOf(t, s, res.RunID); got != "console" {
			t.Fatalf("%s: origin %q", name, got)
		}
		answer(res, by)
		if !marks.last(t) {
			t.Errorf("%s: a console run lost the console mark after its wait", name)
		}
	}

	// Public page, API, MCP, trigger and agent runs: no mark before or after the wait.
	for _, source := range []string{"web", "api", "mcp", "trigger", "agent"} {
		res, err := s.RunAsApp(ctx, "o1", id, source, source+":u", RunInput{}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := originOf(t, s, res.RunID); got != "" {
			t.Fatalf("%s: origin %q", source, got)
		}
		answer(res, worker)
		if marks.last(t) {
			t.Errorf("%s: a run that did not come from the console got the console mark", source)
		}
	}
}

// Without an Origin nothing is recorded and nothing is restored.
func TestNoOriginRecordsNothing(t *testing.T) {
	s, f, db := setupWith(t, Options{})
	marks := &markSvc{fakeServices: f}
	s.svc = marks
	ctx := context.Background()
	id := create(t, s, "flow", toolAfterReview())
	res, err := s.Run(asConsole(ctx), "o1", "vw", id, RunInput{}, nil, nil)
	if err != nil || res.Status != "waiting" {
		t.Fatalf("%+v %v", res, err)
	}
	if originOf(t, s, res.RunID) != "" {
		t.Fatal("an origin was recorded")
	}
	if err := s.AnswerByToken(ctx, tokenOf(t, res.Waits[0]), map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
	}
	s.bg.Wait()
	if runStatus(t, db, res.RunID) != "succeeded" || marks.last(t) {
		t.Fatal("the run should end without a mark")
	}
}
