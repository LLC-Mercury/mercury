package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mercury/internal/identity"
	"mercury/internal/llm"
	"mercury/internal/store"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type fakeNotifier struct {
	mu   sync.Mutex
	list []Notification
	err  error
}

func (f *fakeNotifier) Notify(_ context.Context, n Notification) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.list = append(f.list, n)
	return f.err
}

func (f *fakeNotifier) sent() []Notification {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Notification{}, f.list...)
}

// ends collects the OnFinish calls.
type ends struct {
	mu   sync.Mutex
	list []RunEnd
}

func (e *ends) add(x RunEnd) {
	e.mu.Lock()
	e.list = append(e.list, x)
	e.mu.Unlock()
}

func (e *ends) last(t *testing.T) *RunResult {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.list) == 0 {
		t.Fatal("no run ended")
	}
	return e.list[len(e.list)-1].Result
}

func humanStep(id string, h humanNode) Node { return node(id, "human", h) }

func reviewFields() []InputField {
	return []InputField{
		{Name: "approved", Label: "Approve", Type: "checkbox"},
		{Name: "comment", Label: "Comment", Type: "text", Required: true},
		{Name: "score", Label: "Score", Type: "number"},
		{Name: "level", Label: "Level", Type: "select", Options: []string{"low", "high"}},
	}
}

// reviewGraph: start → draft → review (a person) → end.
func reviewGraph(onTimeout string) *Graph {
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{Inputs: []InputField{{Name: "topic", Type: "text", Required: true}, {Name: "email", Type: "text"}}}),
			node("draft", "variables", variablesNode{Vars: []NamedValue{{Name: "v", Value: "Draft about {{start.topic}}"}}}),
			humanStep("review", humanNode{Title: "Review {{start.topic}}", Message: "Check: {{draft.v}}", Fields: reviewFields(),
				SubmitLabel: "Send", TimeoutHours: 72, OnTimeout: onTimeout, Notify: HumanNotify{Email: "boss@x.test, {{start.email}}", TelegramChat: "42"}}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "approved", Value: "{{review.approved}}"},
				{Name: "comment", Value: "{{review.comment}}"}, {Name: "by", Value: "{{review.responded_by}}"}, {Name: "draft", Value: "{{draft.v}}"}}}),
		},
		Edges: []Edge{edge("start", "", "draft"), edge("draft", "", "review"), edge("review", "", "end")},
	}
	if onTimeout == "branch" {
		g.Nodes = append(g.Nodes, node("late", "end", endNode{Outputs: []NamedValue{{Name: "late", Value: "{{review.timed_out}}"}}}))
		g.Edges = append(g.Edges, edge("review", "timeout", "late"))
	}
	return g
}

func tokenOf(t *testing.T, w WaitInfo) string {
	t.Helper()
	_, tok, ok := strings.Cut(w.Link, "/w/")
	if !ok || !strings.HasPrefix(tok, WaitTokenPrefix) {
		t.Fatalf("link %q", w.Link)
	}
	return tok
}

func runStatus(t *testing.T, db *store.DB, runID string) string {
	t.Helper()
	var st string
	if err := db.R.QueryRow(`SELECT status FROM flow_runs WHERE id = ?`, runID).Scan(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

func traceNode(d *RunDetail, nodeID string) *NodeEvent {
	for i := range d.Nodes {
		if d.Nodes[i].NodeID == nodeID {
			return &d.Nodes[i]
		}
	}
	return nil
}

func TestHumanPauseAndResume(t *testing.T) {
	notes := &fakeNotifier{}
	s, _, db := setupWith(t, Options{Notifier: notes, PublicURL: "https://m.test/"})
	ctx := context.Background()
	id := create(t, s, "flow", reviewGraph(""))
	var ev events
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"topic": "cats", "email": "ann@x.test"}}, nil, ev.add)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "waiting" || len(res.Waits) != 1 || res.Waits[0].NodeID != "review" || res.Waits[0].Title != "Review cats" {
		t.Fatalf("result %+v", res)
	}
	if st := ev.status("review"); len(st) != 1 || st[0] != "waiting" {
		t.Fatalf("review events %v", st)
	}
	if st := ev.status("end"); len(st) != 0 {
		t.Fatalf("end ran before the answer: %v", st)
	}
	w := res.Waits[0]
	if !strings.HasPrefix(w.Link, "https://m.test/w/fw_") || w.ExpiresAt.Sub(time.Now()) < 71*time.Hour {
		t.Fatalf("wait %+v", w)
	}
	if got := runStatus(t, db, res.RunID); got != "waiting" {
		t.Fatalf("run status %s", got)
	}
	if s.Active.Load() != 0 || len(s.sem) != 0 {
		t.Fatalf("a waiting run holds a slot: active %d, sem %d", s.Active.Load(), len(s.sem))
	}
	// The token itself is never stored.
	var n int
	db.R.QueryRow(`SELECT COUNT(*) FROM flow_waits WHERE token_hash = ?`, []byte(tokenOf(t, w))).Scan(&n)
	if n != 0 {
		t.Fatal("the token is stored in clear")
	}

	// The notifier got the link and the addresses, after the wait was stored.
	s.bg.Wait()
	sent := notes.sent()
	if len(sent) != 1 || sent[0].Link != w.Link || strings.Join(sent[0].Email, ",") != "boss@x.test,ann@x.test" ||
		sent[0].TelegramChat != "42" || sent[0].Text != "Check: Draft about cats" || sent[0].Title != "Review cats" ||
		sent[0].FlowName != "Test" || sent[0].RunID != res.RunID || sent[0].WaitID != w.ID || !sent[0].ExpiresAt.Equal(w.ExpiresAt) {
		t.Fatalf("notifications %+v", sent)
	}

	// The trace shows the step waiting with what the person sees.
	tr, err := s.RunTrace(ctx, "o1", "vw", id, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	rv := traceNode(tr, "review")
	if tr.Status != "waiting" || rv == nil || rv.Status != "waiting" || rv.Inputs["message"] != "Check: Draft about cats" {
		t.Fatalf("trace %+v / %+v", tr.RunSummary, rv)
	}
	list, err := s.Runs(ctx, "o1", "vw", id, "", 10)
	if err != nil || len(list) != 1 || list[0].Status != "waiting" {
		t.Fatalf("runs %+v %v", list, err)
	}

	tok := tokenOf(t, w)
	pw, err := s.PublicWait(ctx, tok)
	if err != nil || pw.Status != "waiting" || pw.Title != "Review cats" || pw.Message != "Check: Draft about cats" ||
		len(pw.Fields) != 4 || pw.SubmitLabel != "Send" || pw.FlowName != "Test" {
		t.Fatalf("public wait %+v %v", pw, err)
	}
	if _, err := s.PublicWait(ctx, "fw_nope"); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("unknown token: %v", err)
	}

	// Answers are checked like start inputs.
	var ve *identity.ValidationError
	if err := s.AnswerByToken(ctx, tok, map[string]any{"approved": true}); !errors.As(err, &ve) || ve.Field != "values.comment" || ve.Reason != "required" {
		t.Fatalf("missing field: %v", err)
	}
	if err := s.AnswerByToken(ctx, tok, map[string]any{"comment": "x", "score": "lots"}); !errors.As(err, &ve) || ve.Field != "values.score" {
		t.Fatalf("bad number: %v", err)
	}
	if err := s.AnswerByToken(ctx, tok, map[string]any{"comment": "x", "level": "mid"}); !errors.As(err, &ve) || ve.Reason != "not_an_option" {
		t.Fatalf("bad option: %v", err)
	}

	if err := s.AnswerByToken(ctx, tok, map[string]any{"approved": true, "comment": "fine", "score": "7"}); err != nil {
		t.Fatal(err)
	}
	s.bg.Wait()
	if err := s.AnswerByToken(ctx, tok, map[string]any{"comment": "again"}); !errors.Is(err, ErrWaitClosed) {
		t.Fatalf("second answer: %v", err)
	}
	tr, err = s.RunTrace(ctx, "o1", "vw", id, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Status != "succeeded" || tr.Outputs["approved"] != true || tr.Outputs["comment"] != "fine" || tr.Outputs["by"] != "link" ||
		tr.Outputs["draft"] != "Draft about cats" {
		t.Fatalf("finished run %+v %v", tr.RunSummary, tr.Outputs)
	}
	rv = traceNode(tr, "review")
	if rv == nil || rv.Status != "succeeded" || rv.Inputs["message"] != "Check: Draft about cats" || rv.Outputs["comment"] != "fine" ||
		rv.Outputs["score"] != float64(7) || rv.Outputs["timed_out"] != false || rv.Outputs["responded_at"] == "" || rv.ID != w.ID {
		t.Fatalf("review in trace %+v", rv)
	}
	if len(tr.Nodes) != 4 {
		t.Fatalf("trace has %d nodes", len(tr.Nodes))
	}
	if e := traceNode(tr, "end"); e == nil || e.Seq <= rv.Seq {
		t.Fatalf("order: review %d, end %+v", rv.Seq, e)
	}
	pw, _ = s.PublicWait(ctx, tok)
	if pw.Status != "answered" {
		t.Fatalf("public wait after answer %+v", pw)
	}
	waits, err := s.Waits(ctx, "o1", "vw", id, "")
	if err != nil || len(waits) != 1 || waits[0].Status != "answered" || waits[0].RespondedBy != "link" || waits[0].AnsweredAt == nil ||
		waits[0].Values["comment"] != "fine" || waits[0].RunID != res.RunID {
		t.Fatalf("waits %+v %v", waits, err)
	}
	db.R.QueryRow(`SELECT COUNT(*) FROM flow_run_state`).Scan(&n)
	if n != 0 {
		t.Fatal("the state of a finished run is kept")
	}
}

func TestHumanStepsInSequence(t *testing.T) {
	s, _, db := setupWith(t, Options{PublicURL: "http://m.test"})
	var done ends
	s.OnFinish(done.add)
	ctx := context.Background()
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{Inputs: []InputField{{Name: "n", Type: "number"}}}),
			humanStep("first", humanNode{Title: "First", Fields: []InputField{{Name: "a", Type: "number", Required: true}}}),
			node("sum", "code", codeNode{Code: "function main({x, y}) { return {v: x + y} }",
				Inputs: []NamedValue{{Name: "x", Value: "{{start.n}}"}, {Name: "y", Value: "{{first.a}}"}}}),
			humanStep("second", humanNode{Title: "Second: {{sum.v}}", Fields: []InputField{{Name: "b", Type: "number", Required: true}}}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "total", Value: "{{sum.v}}"}, {Name: "b", Value: "{{second.b}}"}}}),
		},
		Edges: []Edge{edge("start", "", "first"), edge("first", "", "sum"), edge("sum", "", "second"), edge("second", "", "end")},
	}
	id := create(t, s, "flow", g)
	if _, err := s.Publish(ctx, "o1", "ed", id, ""); err != nil {
		t.Fatal(err)
	}
	res, err := s.RunAsApp(ctx, "o1", id, "api", "api:bob", RunInput{Inputs: map[string]any{"n": 2}}, nil, nil)
	if err != nil || res.Status != "waiting" || len(res.Waits) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if err := s.AnswerByToken(ctx, tokenOf(t, res.Waits[0]), map[string]any{"a": 3}); err != nil {
		t.Fatal(err)
	}
	s.bg.Wait()
	mid := done.last(t)
	if mid.Status != "waiting" || len(mid.Waits) != 1 || mid.Waits[0].Title != "Second: 5" || mid.RunID != res.RunID {
		t.Fatalf("after the first answer %+v", mid)
	}
	if got := runStatus(t, db, res.RunID); got != "waiting" {
		t.Fatalf("status %s", got)
	}
	if err := s.AnswerByToken(ctx, tokenOf(t, mid.Waits[0]), map[string]any{"b": 10}); err != nil {
		t.Fatal(err)
	}
	s.bg.Wait()
	end := done.last(t)
	if end.Status != "succeeded" || end.Outputs["total"] != float64(5) || end.Outputs["b"] != float64(10) {
		t.Fatalf("end %+v", end)
	}
	done.mu.Lock()
	e := done.list[len(done.list)-1]
	done.mu.Unlock()
	if e.Source != "api" || e.EndUser != "api:bob" || e.FlowID != id || e.OrbitID != "o1" {
		t.Fatalf("run end %+v", e)
	}
	tr, _ := s.RunTrace(ctx, "o1", "vw", id, res.RunID)
	if tr.Status != "succeeded" || tr.Version == nil || len(tr.Nodes) != 5 || tr.Steps < 5 {
		t.Fatalf("trace %+v, %d nodes", tr.RunSummary, len(tr.Nodes))
	}
}

func TestHumanTimeout(t *testing.T) {
	for _, mode := range []string{"fail", "branch"} {
		t.Run(mode, func(t *testing.T) {
			clk := &fakeClock{t: time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)}
			s, _, db := setupWith(t, Options{Now: clk.Now})
			var done ends
			s.OnFinish(done.add)
			ctx := context.Background()
			id := create(t, s, "flow", reviewGraph(mode))
			res, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"topic": "dogs"}}, nil, nil)
			if err != nil || res.Status != "waiting" {
				t.Fatalf("%+v %v", res, err)
			}
			if !res.Waits[0].ExpiresAt.Equal(clk.Now().Add(72 * time.Hour)) {
				t.Fatalf("expires %v", res.Waits[0].ExpiresAt)
			}
			clk.Add(71 * time.Hour)
			s.TickWaits(ctx)
			s.bg.Wait()
			if got := runStatus(t, db, res.RunID); got != "waiting" {
				t.Fatalf("expired too early: %s", got)
			}
			clk.Add(time.Hour)
			// Past the deadline but before the loop: the link is closed already.
			tok := tokenOf(t, res.Waits[0])
			if err := s.AnswerByToken(ctx, tok, map[string]any{"comment": "late"}); !errors.Is(err, ErrWaitClosed) {
				t.Fatalf("late answer: %v", err)
			}
			if pw, _ := s.PublicWait(ctx, tok); pw.Status != "expired" {
				t.Fatalf("public %+v", pw)
			}
			s.TickWaits(ctx)
			s.bg.Wait()
			last := done.last(t)
			tr, _ := s.RunTrace(ctx, "o1", "vw", id, res.RunID)
			rv := traceNode(tr, "review")
			if mode == "fail" {
				if last.Status != "failed" || last.ErrorCode != "wait_timeout" || last.ErrorNode != "review" || tr.Status != "failed" ||
					rv.Status != "failed" || traceNode(tr, "end") != nil {
					t.Fatalf("fail: %+v / %+v / %+v", last, tr.RunSummary, rv)
				}
			} else {
				if last.Status != "succeeded" || last.Outputs["late"] != true || tr.Status != "succeeded" || rv.Handle != "timeout" ||
					rv.Outputs["comment"] != "" || rv.Outputs["approved"] != false || rv.Outputs["timed_out"] != true {
					t.Fatalf("branch: %+v / %+v / %+v", last, tr.RunSummary, rv)
				}
				if e := traceNode(tr, "end"); e == nil || e.Status != "skipped" {
					t.Fatalf("answered path: %+v", e)
				}
			}
			if pw, _ := s.PublicWait(ctx, tok); pw.Status != "expired" {
				t.Fatalf("public %+v", pw)
			}
		})
	}
}

func TestHumanResumeAfterRestart(t *testing.T) {
	s, f, db := setupWith(t, Options{PublicURL: "http://m.test"})
	ctx := context.Background()
	id := create(t, s, "flow", reviewGraph(""))
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"topic": "fish"}}, nil, nil)
	if err != nil || res.Status != "waiting" {
		t.Fatalf("%+v %v", res, err)
	}
	// The draft changes while the run waits: the run keeps its own graph.
	g := reviewGraph("")
	g.Nodes[1] = node("draft", "variables", variablesNode{Vars: []NamedValue{{Name: "v", Value: "changed"}}})
	fl, _ := s.Get(ctx, "o1", "ed", id)
	raw, _ := json.Marshal(g)
	if _, err := s.Save(ctx, "o1", "ed", id, SaveInput{Graph: raw, Revision: fl.Revision}); err != nil {
		t.Fatal(err)
	}

	// A new service on the same database, as after a restart.
	s2 := New(db, roles{"ed": identity.RoleEditor, "vw": identity.RoleViewer}, f, Options{PublicURL: "http://m.test"})
	if got := runStatus(t, db, res.RunID); got != "waiting" {
		t.Fatalf("a waiting run was touched by the restart: %s", got)
	}
	if err := s2.AnswerByToken(ctx, tokenOf(t, res.Waits[0]), map[string]any{"comment": "ok", "approved": true}); err != nil {
		t.Fatal(err)
	}
	s2.bg.Wait()
	tr, _ := s2.RunTrace(ctx, "o1", "vw", id, res.RunID)
	if tr.Status != "succeeded" || tr.Outputs["comment"] != "ok" || tr.Outputs["draft"] != "Draft about fish" {
		t.Fatalf("after restart %+v %v", tr.RunSummary, tr.Outputs)
	}
}

func TestHumanConcurrentAnswers(t *testing.T) {
	s, _, db := setup(t)
	ctx := context.Background()
	id := create(t, s, "flow", reviewGraph(""))
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"topic": "x"}}, nil, nil)
	if err != nil || res.Status != "waiting" {
		t.Fatalf("%+v %v", res, err)
	}
	tok := tokenOf(t, res.Waits[0])
	errs := make(chan error, 8)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- s.AnswerByToken(ctx, tok, map[string]any{"comment": fmt.Sprint("answer ", i)})
		}(i)
	}
	wg.Wait()
	close(errs)
	won := 0
	for err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, ErrWaitClosed):
			t.Fatal(err)
		}
	}
	s.bg.Wait()
	if won != 1 {
		t.Fatalf("%d answers won", won)
	}
	if got := runStatus(t, db, res.RunID); got != "succeeded" {
		t.Fatalf("status %s", got)
	}
	var n int
	db.R.QueryRow(`SELECT COUNT(*) FROM node_runs WHERE run_id = ? AND node_id = 'end'`, res.RunID).Scan(&n)
	if n != 1 {
		t.Fatalf("end ran %d times", n)
	}
}

func TestHumanStopWhileWaiting(t *testing.T) {
	s, _, db := setup(t)
	var done ends
	s.OnFinish(done.add)
	ctx := context.Background()
	id := create(t, s, "flow", reviewGraph(""))
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"topic": "x"}}, nil, nil)
	if err != nil || res.Status != "waiting" {
		t.Fatalf("%+v %v", res, err)
	}
	if err := s.Stop(ctx, "o2", "vw", res.RunID); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("stop from another orbit: %v", err)
	}
	if err := s.Stop(ctx, "o1", "vw", res.RunID); err != nil {
		t.Fatal(err)
	}
	if got := runStatus(t, db, res.RunID); got != "stopped" {
		t.Fatalf("status %s", got)
	}
	if last := done.last(t); last.Status != "stopped" || last.RunID != res.RunID {
		t.Fatalf("run end %+v", last)
	}
	tok := tokenOf(t, res.Waits[0])
	if pw, _ := s.PublicWait(ctx, tok); pw.Status != "cancelled" {
		t.Fatalf("public %+v", pw)
	}
	if err := s.AnswerByToken(ctx, tok, map[string]any{"comment": "x"}); !errors.Is(err, ErrWaitClosed) {
		t.Fatalf("answer after stop: %v", err)
	}
	if err := s.Stop(ctx, "o1", "vw", res.RunID); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("second stop: %v", err)
	}
	tr, _ := s.RunTrace(ctx, "o1", "vw", id, res.RunID)
	if rv := traceNode(tr, "review"); rv == nil || rv.Status != "stopped" {
		t.Fatalf("review %+v", rv)
	}

	// Through the Service API key and the public page as well.
	if _, err := s.Publish(ctx, "o1", "ed", id, ""); err != nil {
		t.Fatal(err)
	}
	_, secret, err := s.CreateKey(ctx, "o1", "ed", id, "k")
	if err != nil {
		t.Fatal(err)
	}
	res, err = s.RunWithKey(ctx, secret, "", RunInput{Inputs: map[string]any{"topic": "x"}}, nil, nil)
	if err != nil || res.Status != "waiting" {
		t.Fatalf("%+v %v", res, err)
	}
	if err := s.StopWithKey(ctx, secret, res.RunID); err != nil {
		t.Fatal(err)
	}
	res, err = s.RunAsApp(ctx, "o1", id, "web", "v:abc", RunInput{Inputs: map[string]any{"topic": "x"}}, nil, nil)
	if err != nil || res.Status != "waiting" {
		t.Fatalf("%+v %v", res, err)
	}
	if err := s.StopAsApp(id, "v:other", res.RunID); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("someone else's run: %v", err)
	}
	if err := s.StopAsApp(id, "v:abc", res.RunID); err != nil {
		t.Fatal(err)
	}
	if got := runStatus(t, db, res.RunID); got != "stopped" {
		t.Fatalf("status %s", got)
	}
}

// A waiting run gives its slot back; an answer that finds the server busy
// stays stored and the wait loop feeds it in later.
func TestHumanSlotsAndBusyResume(t *testing.T) {
	s, _, db := setupWith(t, Options{MaxRuns: 2})
	ctx := context.Background()
	id := create(t, s, "flow", reviewGraph(""))
	var runs []*RunResult
	for i := 0; i < 5; i++ {
		res, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"topic": "x"}}, nil, nil)
		if err != nil || res.Status != "waiting" {
			t.Fatalf("run %d: %+v %v", i, res, err)
		}
		runs = append(runs, res)
	}
	// Fill every slot, then answer.
	s.sem <- struct{}{}
	s.sem <- struct{}{}
	if _, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"topic": "x"}}, nil, nil); !errors.Is(err, ErrBusy) {
		t.Fatalf("full server: %v", err)
	}
	if err := s.AnswerByToken(ctx, tokenOf(t, runs[0].Waits[0]), map[string]any{"comment": "ok"}); err != nil {
		t.Fatal(err)
	}
	s.bg.Wait()
	s.TickWaits(ctx)
	s.bg.Wait()
	if got := runStatus(t, db, runs[0].RunID); got != "waiting" {
		t.Fatalf("resumed on a full server: %s", got)
	}
	<-s.sem
	<-s.sem
	s.TickWaits(ctx)
	s.bg.Wait()
	if got := runStatus(t, db, runs[0].RunID); got != "succeeded" {
		t.Fatalf("not resumed later: %s", got)
	}
}

// Two people in parallel branches: the run waits for both.
func TestHumanParallelWaits(t *testing.T) {
	s, _, db := setupWith(t, Options{PublicURL: "http://m.test"})
	var done ends
	s.OnFinish(done.add)
	ctx := context.Background()
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			humanStep("legal", humanNode{Fields: []InputField{{Name: "ok", Type: "checkbox"}}}),
			humanStep("money", humanNode{Fields: []InputField{{Name: "ok", Type: "checkbox"}}}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "legal", Value: "{{legal.ok}}"}, {Name: "money", Value: "{{money.ok}}"}}}),
		},
		Edges: []Edge{edge("start", "", "legal"), edge("start", "", "money"), edge("legal", "", "end"), edge("money", "", "end")},
	}
	id := create(t, s, "flow", g)
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{}, nil, nil)
	if err != nil || res.Status != "waiting" || len(res.Waits) != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	if res.Waits[0].Title != "Legal" {
		t.Fatalf("a wait without a title takes the step's: %+v", res.Waits[0])
	}
	if err := s.AnswerByToken(ctx, tokenOf(t, res.Waits[0]), map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
	}
	s.bg.Wait()
	if last := done.last(t); last.Status != "waiting" || len(last.Waits) != 0 {
		t.Fatalf("after one answer %+v", last)
	}
	if got := runStatus(t, db, res.RunID); got != "waiting" {
		t.Fatalf("status %s", got)
	}
	if err := s.AnswerByToken(ctx, tokenOf(t, res.Waits[1]), map[string]any{"ok": false}); err != nil {
		t.Fatal(err)
	}
	s.bg.Wait()
	if last := done.last(t); last.Status != "succeeded" || last.Outputs["legal"] != true || last.Outputs["money"] != false {
		t.Fatalf("end %+v", last)
	}
}

func TestHumanConsoleRespondAndList(t *testing.T) {
	notes := &fakeNotifier{err: errors.New("smtp is down")}
	s, _, _ := setupWith(t, Options{Notifier: notes})
	ctx := context.Background()
	id := create(t, s, "flow", reviewGraph(""))
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"topic": "x"}}, nil, nil)
	if err != nil || res.Status != "waiting" {
		t.Fatalf("%+v %v", res, err)
	}
	s.bg.Wait()
	list, err := s.Waits(ctx, "o1", "vw", id, "waiting")
	if err != nil || len(list) != 1 || list[0].NotifyError != "smtp is down" || list[0].Message != "Check: Draft about x" || len(list[0].Fields) != 4 {
		t.Fatalf("list %+v %v", list, err)
	}
	if _, err := s.Waits(ctx, "o1", "vw", id, "bogus"); err == nil {
		t.Fatal("bad status filter")
	}
	if err := s.Respond(ctx, "o1", "vw", id, list[0].ID, map[string]any{"comment": "x"}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer answers: %v", err)
	}
	if err := s.Respond(ctx, "o1", "ed", "other", list[0].ID, map[string]any{"comment": "x"}); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("wrong flow: %v", err)
	}
	if err := s.Respond(ctx, "o1", "ed", id, list[0].ID, map[string]any{"comment": "from the console"}); err != nil {
		t.Fatal(err)
	}
	s.bg.Wait()
	tr, _ := s.RunTrace(ctx, "o1", "vw", id, res.RunID)
	if tr.Status != "succeeded" || tr.Outputs["by"] != "ed@x.test" {
		t.Fatalf("%+v %v", tr.RunSummary, tr.Outputs)
	}
	if list, _ := s.Waits(ctx, "o1", "vw", id, "waiting"); len(list) != 0 {
		t.Fatalf("still waiting %+v", list)
	}
	if list, _ := s.Waits(ctx, "o1", "vw", id, "answered"); len(list) != 1 || list[0].RespondedBy != "ed@x.test" {
		t.Fatalf("answered %+v", list)
	}
}

func TestHumanChecks(t *testing.T) {
	start := node("start", "start", startNode{})
	ok := humanNode{Fields: []InputField{{Name: "a", Type: "text"}}}
	cases := []struct {
		name, kind string
		g          Graph
		want       string
	}{
		{"ok", "flow", Graph{Nodes: []Node{start, humanStep("h", ok)}, Edges: []Edge{edge("start", "", "h")}}, ""},
		{"in a loop", "flow", Graph{Nodes: []Node{start,
			node("each", "loop", loopNode{Items: "[]"}),
			func() Node { n := humanStep("h", ok); n.Parent = "each"; return n }()},
			Edges: []Edge{edge("start", "", "each")}}, "human_in_loop@h"},
		{"in a chat", "chat", Graph{Nodes: []Node{start, humanStep("h", ok),
			node("answer", "answer", answerNode{Text: "hi"})}, Edges: []Edge{edge("start", "", "h"), edge("h", "", "answer")}}, "human_in_chat@h"},
		{"no fields", "flow", Graph{Nodes: []Node{start, humanStep("h", humanNode{})}, Edges: []Edge{edge("start", "", "h")}}, "required@h"},
		{"bad timeout", "flow", Graph{Nodes: []Node{start, humanStep("h", humanNode{Fields: ok.Fields, TimeoutHours: 721})}}, "bad_timeout@h"},
		{"bad on_timeout", "flow", Graph{Nodes: []Node{start, humanStep("h", humanNode{Fields: ok.Fields, OnTimeout: "retry"})}}, "bad_on_timeout@h"},
		{"reserved name", "flow", Graph{Nodes: []Node{start, humanStep("h", humanNode{Fields: []InputField{{Name: "timed_out", Type: "text"}}})}}, "reserved_name@h"},
		{"duplicate name", "flow", Graph{Nodes: []Node{start, humanStep("h", humanNode{Fields: []InputField{{Name: "a", Type: "text"}, {Name: "a", Type: "text"}}})}}, "duplicate_name@h"},
		{"timeout handle without branch", "flow", Graph{Nodes: []Node{start, humanStep("h", ok), node("e", "end", endNode{})},
			Edges: []Edge{edge("start", "", "h"), edge("h", "timeout", "e")}}, "bad_handle"},
		{"timeout handle with branch", "flow", Graph{Nodes: []Node{start, humanStep("h", humanNode{Fields: ok.Fields, OnTimeout: "branch"}), node("e", "end", endNode{})},
			Edges: []Edge{edge("start", "", "h"), edge("h", "timeout", "e")}}, ""},
	}
	many := Graph{Nodes: []Node{start}}
	for i := 0; i < 11; i++ {
		id := fmt.Sprintf("h%d", i)
		many.Nodes = append(many.Nodes, humanStep(id, ok))
		many.Edges = append(many.Edges, edge("start", "", id))
	}
	cases = append(cases, struct {
		name, kind string
		g          Graph
		want       string
	}{"eleven", "flow", many, "too_many_human@h10"})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := codes(Check(&c.g, c.kind))
			if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
				t.Fatalf("issues %q, want %q", got, c.want)
			}
		})
	}
	// Outputs: the fields, typed, and the step's own three.
	h := &humanNode{Fields: []InputField{{Name: "n", Type: "number"}, {Name: "c", Type: "checkbox"}}}
	outs := h.outputs(nil)
	if len(outs) != 5 || outs[0].Type != "number" || outs[1].Type != "boolean" || outs[4].Name != "timed_out" {
		t.Fatalf("outputs %+v", outs)
	}
}

func TestHumanToolInfo(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	id := create(t, s, "flow", reviewGraph(""))
	if _, err := s.Publish(ctx, "o1", "ed", id, ""); err != nil {
		t.Fatal(err)
	}
	info, err := s.ToolInfo(ctx, "o1", id)
	if err != nil || !info.HasHuman {
		t.Fatalf("%+v %v", info, err)
	}
	plain := create(t, s, "flow", starter(CreateInput{Kind: "flow"}))
	s.Publish(ctx, "o1", "ed", plain, "")
	if info, _ := s.ToolInfo(ctx, "o1", plain); info.HasHuman {
		t.Fatal("a plain flow waits for a person")
	}
}

func TestNotifyEmails(t *testing.T) {
	got := notifyEmails(" a@b.c, A@B.C;x@y.z  nope, @bad, bad@, <evil>@x.y ")
	if strings.Join(got, ",") != "a@b.c,x@y.z" {
		t.Fatalf("%v", got)
	}
}

// A branch that is already running when a step starts to wait finishes; the
// steps behind it start only after the answer.
func TestHumanRunningBranchFinishes(t *testing.T) {
	s, f, _ := setupWith(t, Options{PublicURL: "http://m.test"})
	ctx := context.Background()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	f.generate = func(llm.Request) (string, error) {
		entered <- struct{}{}
		<-release
		return "slow done", nil
	}
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			node("slow", "llm", llmNode{CredentialID: "c", Model: "m", Prompt: "hi", Output: "text"}),
			node("after", "variables", variablesNode{Vars: []NamedValue{{Name: "v", Value: "after {{slow.text}}"}}}),
			node("quick", "variables", variablesNode{Vars: []NamedValue{{Name: "v", Value: "q"}}}),
			humanStep("ask", humanNode{Fields: []InputField{{Name: "ok", Type: "checkbox"}}}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "after", Value: "{{after.v}}"}, {Name: "ok", Value: "{{ask.ok}}"}}}),
		},
		Edges: []Edge{edge("start", "", "slow"), edge("slow", "", "after"), edge("after", "", "end"),
			edge("start", "", "quick"), edge("quick", "", "ask"), edge("ask", "", "end")},
	}
	id := create(t, s, "flow", g)
	resc := make(chan *RunResult, 1)
	var ev events
	go func() {
		res, err := s.Run(ctx, "o1", "vw", id, RunInput{}, nil, ev.add)
		if err != nil {
			t.Error(err)
		}
		resc <- res
	}()
	<-entered
	// Wait until the step waits, then let the model answer.
	for deadline := time.Now().Add(5 * time.Second); len(ev.status("ask")) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the step never waited")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(release)
	res := <-resc
	if res == nil || res.Status != "waiting" {
		t.Fatalf("%+v", res)
	}
	if st := ev.status("slow"); len(st) == 0 || st[len(st)-1] != "succeeded" {
		t.Fatalf("the running branch did not finish: %v", st)
	}
	if st := ev.status("after"); len(st) != 0 {
		t.Fatalf("a new step started while the run paused: %v", st)
	}
	if err := s.AnswerByToken(ctx, tokenOf(t, res.Waits[0]), map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
	}
	s.bg.Wait()
	tr, _ := s.RunTrace(ctx, "o1", "vw", id, res.RunID)
	if tr.Status != "succeeded" || tr.Outputs["after"] != "after slow done" || tr.Outputs["ok"] != true {
		t.Fatalf("%+v %v", tr.RunSummary, tr.Outputs)
	}
	if f.calls.Load() != 1 {
		t.Fatalf("the model ran %d times", f.calls.Load())
	}
}

// An answer that comes while the run is going on after another answer is
// fed in by that same part of the run.
func TestHumanAnswerWhileRunning(t *testing.T) {
	s, f, _ := setupWith(t, Options{PublicURL: "http://m.test"})
	var done ends
	s.OnFinish(done.add)
	ctx := context.Background()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	f.generate = func(llm.Request) (string, error) {
		entered <- struct{}{}
		<-release
		return "checked", nil
	}
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			humanStep("legal", humanNode{Fields: []InputField{{Name: "ok", Type: "checkbox"}}}),
			node("slow", "llm", llmNode{CredentialID: "c", Model: "m", Prompt: "hi", Output: "text"}),
			humanStep("money", humanNode{Fields: []InputField{{Name: "ok", Type: "checkbox"}}}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "slow", Value: "{{slow.text}}"}, {Name: "money", Value: "{{money.ok}}"}}}),
		},
		Edges: []Edge{edge("start", "", "legal"), edge("legal", "", "slow"), edge("slow", "", "end"),
			edge("start", "", "money"), edge("money", "", "end")},
	}
	id := create(t, s, "flow", g)
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{}, nil, nil)
	if err != nil || len(res.Waits) != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	if err := s.AnswerByToken(ctx, tokenOf(t, res.Waits[0]), map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
	}
	<-entered // the run goes on and the model works
	if err := s.AnswerByToken(ctx, tokenOf(t, res.Waits[1]), map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
	}
	close(release)
	s.bg.Wait()
	if last := done.last(t); last.Status != "succeeded" || last.Outputs["slow"] != "checked" || last.Outputs["money"] != true {
		t.Fatalf("%+v", last)
	}
}

// A title rendered with line breaks becomes one line: notifications refuse a
// subject of several lines, and the console shows the same title.
func TestHumanTitleOneLine(t *testing.T) {
	notes := &fakeNotifier{}
	s, _, _ := setupWith(t, Options{Notifier: notes, PublicURL: "https://m.test/"})
	ctx := context.Background()
	g := reviewGraph("")
	for i := range g.Nodes {
		if g.Nodes[i].ID == "review" {
			g.Nodes[i] = humanStep("review", humanNode{Title: "Review\r\n {{start.topic}}\t!", Fields: reviewFields(),
				Notify: HumanNotify{Email: "boss@x.test"}})
		}
	}
	id := create(t, s, "flow", g)
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"topic": "big\ncats"}}, nil, nil)
	if err != nil || res.Status != "waiting" {
		t.Fatalf("%+v %v", res, err)
	}
	if res.Waits[0].Title != "Review big cats !" {
		t.Fatalf("title %q", res.Waits[0].Title)
	}
	s.bg.Wait()
	if sent := notes.sent(); len(sent) != 1 || sent[0].Title != "Review big cats !" {
		t.Fatalf("sent %+v", sent)
	}
	list, err := s.Waits(ctx, "o1", "vw", id, "")
	if err != nil || len(list) != 1 || list[0].Title != "Review big cats !" {
		t.Fatalf("console %+v %v", list, err)
	}
}

// A Stop that lands after the steps ended but before the pause is saved
// wins: the run ends stopped, its waits closed, and nobody is notified.
func TestHumanStopWhilePausing(t *testing.T) {
	var (
		s       *Service
		runID   atomic.Value
		armed   atomic.Bool
		once    sync.Once
		stopErr = errors.New("Stop was not called")
	)
	now := func() time.Time {
		if armed.Load() {
			once.Do(func() { stopErr = s.Stop(context.Background(), "o1", "vw", runID.Load().(string)) })
		}
		return time.Now()
	}
	notes := &fakeNotifier{}
	s, _, db := setupWith(t, Options{Now: now, Notifier: notes})
	id := create(t, s, "flow", reviewGraph(""))
	res, err := s.Run(context.Background(), "o1", "vw", id, RunInput{Inputs: map[string]any{"topic": "x"}},
		func(r, _ string) error { runID.Store(r); return nil },
		func(e Event) {
			if e.Type == "node" && e.Node.Status == "waiting" {
				armed.Store(true) // the steps are done; the next clock read is while the run is being saved
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	s.bg.Wait()
	if stopErr != nil || res.Status != "stopped" || len(res.Waits) != 0 {
		t.Fatalf("stop %v, result %+v", stopErr, res)
	}
	var open, states int
	db.R.QueryRow(`SELECT COUNT(*) FROM flow_waits WHERE run_id = ? AND status = 'waiting'`, res.RunID).Scan(&open)
	db.R.QueryRow(`SELECT COUNT(*) FROM flow_run_state WHERE run_id = ?`, res.RunID).Scan(&states)
	if st := runStatus(t, db, res.RunID); st != "stopped" || open != 0 || states != 0 || len(notes.sent()) != 0 {
		t.Fatalf("status %s, open waits %d, states %d, notified %d", st, open, states, len(notes.sent()))
	}
}

// A Stop that lands while an answer resumes the run (it is running again but
// its steps have not started) stops it.
func TestHumanStopWhileResuming(t *testing.T) {
	var (
		s       *Service
		db      *store.DB
		runID   atomic.Value
		armed   atomic.Bool
		once    sync.Once
		stopErr = errors.New("Stop was not called")
	)
	now := func() time.Time {
		if armed.Load() {
			var st string
			db.R.QueryRow(`SELECT status FROM flow_runs WHERE id = ?`, runID.Load().(string)).Scan(&st)
			if st == "running" { // the resume is saved; its steps have not run yet
				once.Do(func() { stopErr = s.Stop(context.Background(), "o1", "vw", runID.Load().(string)) })
			}
		}
		return time.Now()
	}
	s, _, db = setupWith(t, Options{Now: now})
	var done ends
	s.OnFinish(done.add)
	ctx := context.Background()
	id := create(t, s, "flow", reviewGraph(""))
	if _, err := s.Publish(ctx, "o1", "ed", id, ""); err != nil {
		t.Fatal(err)
	}
	// The published version: resuming reads it from the database.
	res, err := s.RunAsApp(ctx, "o1", id, "web", "v:abc", RunInput{Inputs: map[string]any{"topic": "x"}}, nil, nil)
	if err != nil || res.Status != "waiting" {
		t.Fatalf("%+v %v", res, err)
	}
	runID.Store(res.RunID)
	armed.Store(true)
	if err := s.AnswerByToken(ctx, tokenOf(t, res.Waits[0]), map[string]any{"approved": true, "comment": "ok"}); err != nil {
		t.Fatal(err)
	}
	s.bg.Wait()
	if stopErr != nil {
		t.Fatalf("stop: %v", stopErr)
	}
	if st := runStatus(t, db, res.RunID); st != "stopped" {
		t.Fatalf("status %s", st)
	}
	if last := done.last(t); last.Status != "stopped" {
		t.Fatalf("run end %+v", last)
	}
}
