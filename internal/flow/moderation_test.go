package flow

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mercury/internal/egress"
	"mercury/internal/identity"
	"mercury/internal/llm"
	"mercury/internal/moderation"
	"mercury/internal/secrets"
	"mercury/internal/store"
)

// setupModerated is a flow service with moderation switched on.
func setupModerated(t *testing.T, client bool) (*Service, *fakeServices, *store.DB, *moderation.Service) {
	t.Helper()
	key := make([]byte, 32)
	rand.Read(key)
	kr, _ := secrets.NewKeyring(key)
	// The service needs the guard at creation and the guard needs the database:
	// setupWith makes the database (and a plain service, which stays unused).
	_, f, db := setupWith(t, Options{})
	rl := roles{"ed": identity.RoleEditor, "vw": identity.RoleViewer}
	opts := moderation.Options{}
	if client {
		opts.Client = egress.NewClient(egress.Options{AllowPrivate: true})
	} else {
		opts.Client = egress.NewClient(egress.Options{})
	}
	mod := moderation.New(db, kr, rl, opts)
	s := New(db, rl, f, Options{Moderator: mod, Keys: kr})
	return s, f, db, mod
}

func chatGraph() *Graph {
	return &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			node("llm", "llm", llmNode{CredentialID: "c", Model: "m", Prompt: "{{sys.query}}", Output: "text"}),
			node("answer", "answer", answerNode{Text: "{{llm.text}}"}),
		},
		Edges: []Edge{edge("start", "", "llm"), edge("llm", "", "answer")},
	}
}

func flowRunMark(t *testing.T, db *store.DB, runID string) (moderated, note, status, answer string) {
	t.Helper()
	if err := db.R.QueryRow(`SELECT moderated, moderation_note, status, answer FROM flow_runs WHERE id = ?`, runID).Scan(&moderated, &note, &status, &answer); err != nil {
		t.Fatal(err)
	}
	return
}

func TestModerationChatFlowInput(t *testing.T) {
	s, f, db, mod := setupModerated(t, true)
	ctx := context.Background()
	id := create(t, s, "chat", chatGraph())
	if _, err := mod.Set(ctx, "o1", "ed", id, moderation.Settings{Input: true, Provider: moderation.ProviderKeywords, Keywords: []string{"weapon"}, Preset: "I can't discuss that."}); err != nil {
		t.Fatal(err)
	}
	var ev events
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Query: "where to buy a WEAPON"}, nil, ev.add)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "succeeded" || res.Answer != "I can't discuss that." || ev.answer.String() != res.Answer || res.ConversationID == "" {
		t.Fatalf("%+v %q", res, ev.answer.String())
	}
	if f.calls.Load() != 0 {
		t.Fatal("the model ran for a flagged question")
	}
	if len(ev.status("llm")) != 0 {
		t.Fatal("the graph ran")
	}
	if m, note, st, ans := flowRunMark(t, db, res.RunID); m != "input" || note != "keyword: weapon" || st != "succeeded" || ans != res.Answer {
		t.Fatalf("recorded %q %q %q %q", m, note, st, ans)
	}
	// The conversation exists and a clean follow-up works in it.
	res2, err := s.Run(ctx, "o1", "vw", id, RunInput{Query: "hello", ConversationID: res.ConversationID}, nil, nil)
	if err != nil || res2.Answer != "reply: hello" {
		t.Fatalf("%+v %v", res2, err)
	}
	if m, _, _, _ := flowRunMark(t, db, res2.RunID); m != "" {
		t.Fatalf("clean run marked %q", m)
	}
	if f.calls.Load() != 1 {
		t.Fatalf("%d model calls", f.calls.Load())
	}
}

func TestModerationFlowInputsAndOutputs(t *testing.T) {
	s, _, db, mod := setupModerated(t, true)
	ctx := context.Background()
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{Inputs: []InputField{{Name: "text", Type: "text"}}}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "result", Value: "{{start.text}}"}, {Name: "n", Value: "1"}}}),
		},
		Edges: []Edge{edge("start", "", "end")},
	}
	id := create(t, s, "flow", g)
	mod.Set(ctx, "o1", "ed", id, moderation.Settings{Input: true, Output: true, Provider: moderation.ProviderKeywords, Keywords: []string{"badword"}, Preset: "Refused."})

	// Input flagged: the outputs the flow declares carry the preset; nothing ran.
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"text": "has badword inside"}}, nil, nil)
	if err != nil || res.Outputs["result"] != "Refused." || res.Outputs["n"] != "Refused." || res.Status != "succeeded" {
		t.Fatalf("%+v %v", res, err)
	}
	if m, _, _, _ := flowRunMark(t, db, res.RunID); m != "input" {
		t.Fatalf("marked %q", m)
	}
	// A clean run passes both checks.
	res, err = s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"text": "fine"}}, nil, nil)
	if err != nil || res.Outputs["result"] != "fine" {
		t.Fatalf("%+v %v", res, err)
	}
	// Output flagged only: switch the input check off, let the flagged text through to the output.
	mod.Set(ctx, "o1", "ed", id, moderation.Settings{Output: true, Provider: moderation.ProviderKeywords, Keywords: []string{"badword"}, Preset: "Refused."})
	res, err = s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"text": "has badword inside"}}, nil, nil)
	if err != nil || res.Outputs["result"] != "Refused." || res.Outputs["n"] != "Refused." {
		t.Fatalf("output: %+v %v", res, err)
	}
	if m, note, st, _ := flowRunMark(t, db, res.RunID); m != "output" || note != "output: keyword: badword" || st != "succeeded" {
		t.Fatalf("marked %q %q %q", m, note, st)
	}
	var stored string
	db.R.QueryRow(`SELECT outputs_json FROM flow_runs WHERE id = ?`, res.RunID).Scan(&stored)
	if strings.Contains(stored, "badword") {
		t.Fatalf("stored outputs %s", stored)
	}
	// The published version is moderated too, through an access point.
	if _, err := s.Publish(ctx, "o1", "ed", id, ""); err != nil {
		t.Fatal(err)
	}
	res, err = s.RunAsApp(ctx, "o1", id, "api", "api:u", RunInput{Inputs: map[string]any{"text": "badword"}}, nil, nil)
	if err != nil || res.Outputs["result"] != "Refused." {
		t.Fatalf("live: %+v %v", res, err)
	}
}

func TestModerationChatFlowOutputIsHeldAndReplaced(t *testing.T) {
	s, f, db, mod := setupModerated(t, true)
	ctx := context.Background()
	id := create(t, s, "chat", chatGraph())
	mod.Set(ctx, "o1", "ed", id, moderation.Settings{Output: true, Provider: moderation.ProviderKeywords, Keywords: []string{"leaked"}, Preset: "Cannot say."})
	f.generate = func(req llm.Request) (string, error) {
		return "the leaked data is here " + req.Messages[len(req.Messages)-1].Content, nil
	}
	var ev events
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Query: "q"}, nil, ev.add)
	if err != nil {
		t.Fatal(err)
	}
	// One answer event, after the check, with the preset; the flagged text never streamed.
	answers := 0
	for _, e := range ev.list {
		if e.Type == "answer" {
			answers++
		}
	}
	if res.Answer != "Cannot say." || ev.answer.String() != "Cannot say." || answers != 1 || strings.Contains(ev.answer.String(), "leaked") {
		t.Fatalf("answer %q streamed %q in %d pieces", res.Answer, ev.answer.String(), answers)
	}
	if m, _, _, ans := flowRunMark(t, db, res.RunID); m != "output" || ans != "Cannot say." {
		t.Fatalf("marked %q answer %q", m, ans)
	}
	// A clean answer is released whole, in one piece.
	f.generate = nil
	var ev2 events
	res, err = s.Run(ctx, "o1", "vw", id, RunInput{Query: "all fine"}, nil, ev2.add)
	if err != nil || res.Answer != "reply: all fine" || ev2.answer.String() != res.Answer {
		t.Fatalf("%+v %v %q", res, err, ev2.answer.String())
	}
	n := 0
	for _, e := range ev2.list {
		if e.Type == "answer" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("released in %d pieces", n)
	}
	// Turned off, the answer streams again.
	mod.Set(ctx, "o1", "ed", id, moderation.Settings{Provider: moderation.ProviderKeywords, Keywords: []string{"leaked"}})
	var ev3 events
	if _, err = s.Run(ctx, "o1", "vw", id, RunInput{Query: "all fine"}, nil, ev3.add); err != nil {
		t.Fatal(err)
	}
	n = 0
	for _, e := range ev3.list {
		if e.Type == "answer" {
			n++
		}
	}
	if n < 3 {
		t.Fatalf("streamed in %d pieces", n)
	}
}

func TestModerationFlowFailOpenAndClosed(t *testing.T) {
	s, f, db, mod := setupModerated(t, true)
	ctx := context.Background()
	id := create(t, s, "chat", chatGraph())
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer down.Close()
	set := func(closed bool) {
		if _, err := mod.Set(ctx, "o1", "ed", id, moderation.Settings{Input: true, Output: true, FailClosed: closed, Provider: moderation.ProviderAPI, URL: down.URL, Preset: "Down."}); err != nil {
			t.Fatal(err)
		}
	}
	set(false)
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Query: "hi"}, nil, nil)
	if err != nil || res.Answer != "reply: hi" {
		t.Fatalf("open: %+v %v", res, err)
	}
	if m, note, _, _ := flowRunMark(t, db, res.RunID); m != "" || !strings.Contains(note, "input: checker failed") || !strings.Contains(note, "output: checker failed") {
		t.Fatalf("open note %q %q", m, note)
	}
	calls := f.calls.Load()
	set(true)
	res, err = s.Run(ctx, "o1", "vw", id, RunInput{Query: "hi"}, nil, nil)
	if err != nil || res.Answer != "Down." || f.calls.Load() != calls {
		t.Fatalf("closed: %+v %v (%d calls)", res, err, f.calls.Load())
	}
	if m, note, _, _ := flowRunMark(t, db, res.RunID); m != "input" || !strings.Contains(note, "checker failed") {
		t.Fatalf("closed note %q %q", m, note)
	}
}

func TestModerationFlowEgressAndModelProvider(t *testing.T) {
	// Default egress policy: a loopback endpoint is not contacted.
	s, _, db, mod := setupModerated(t, false)
	ctx := context.Background()
	id := create(t, s, "chat", chatGraph())
	hit := false
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true; fmt.Fprint(w, `{"flagged":true}`) }))
	defer api.Close()
	mod.Set(ctx, "o1", "ed", id, moderation.Settings{Input: true, Provider: moderation.ProviderAPI, URL: api.URL})
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Query: "hi"}, nil, nil)
	if err != nil || res.Answer != "reply: hi" || hit {
		t.Fatalf("%+v %v hit=%v", res, err, hit)
	}
	if _, note, _, _ := flowRunMark(t, db, res.RunID); !strings.Contains(note, "not allowed") {
		t.Fatalf("note %q", note)
	}

	// The model provider goes through the Models hook.
	s2, _, db2, mod2 := setupModerated(t, true)
	id2 := create(t, s2, "chat", chatGraph())
	db2.W.Exec(`INSERT INTO provider_credentials(id, orbit_id, kind, name, created_by, created_at) VALUES ('c1', 'o1', 'openai', 'P', 'x', 0)`)
	mod2.SetModels(modelsFunc(func(cred, model, text string) (bool, string, error) {
		return strings.Contains(text, "hate"), "hate", nil
	}))
	if _, err := mod2.Set(ctx, "o1", "ed", id2, moderation.Settings{Input: true, Provider: moderation.ProviderModel, CredentialID: "c1", Model: "m", Preset: "No."}); err != nil {
		t.Fatal(err)
	}
	r2, _ := s2.Run(ctx, "o1", "vw", id2, RunInput{Query: "so much hate"}, nil, nil)
	if r2.Answer != "No." {
		t.Fatalf("%+v", r2)
	}
	r3, _ := s2.Run(ctx, "o1", "vw", id2, RunInput{Query: "so much love"}, nil, nil)
	if r3.Answer != "reply: so much love" {
		t.Fatalf("%+v", r3)
	}
}

type modelsFunc func(cred, model, text string) (bool, string, error)

func (f modelsFunc) Moderate(_ context.Context, _, cred, model, text string) (bool, string, error) {
	return f(cred, model, text)
}

func TestModerationAndRedactionTogether(t *testing.T) {
	// Held answers still pass through redaction.
	key := make([]byte, 32)
	rand.Read(key)
	kr, _ := secrets.NewKeyring(key)
	_, f, db := setupWith(t, Options{})
	rl := roles{"ed": identity.RoleEditor, "vw": identity.RoleViewer}
	dek, _ := kr.NewWrappedDEK()
	db.W.Exec(`INSERT INTO secrets_keys(orbit_id, wrapped_dek, created_at) VALUES ('o1', ?, 0)`, dek)
	mod := moderation.New(db, kr, rl, moderation.Options{})
	s := New(db, rl, f, Options{Moderator: mod, Keys: kr})
	ctx := context.Background()
	id := create(t, s, "chat", chatGraph())
	setEnv(t, s, id)
	mod.Set(ctx, "o1", "ed", id, moderation.Settings{Output: true, Provider: moderation.ProviderKeywords, Keywords: []string{"zzz"}})
	f.generate = func(llm.Request) (string, error) { return "key=" + testSecret + "!", nil }
	var ev events
	res, err := s.Run(ctx, "o1", "ed", id, RunInput{Query: "q"}, nil, ev.add)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(struct {
		R *RunResult
		E []Event
	}{res, ev.list})
	if strings.Contains(string(b), testSecret) || res.Answer != "key="+redactMark+"!" {
		t.Fatalf("%s", b)
	}
}
