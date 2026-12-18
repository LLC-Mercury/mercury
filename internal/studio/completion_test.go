package studio

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"mercury/internal/identity"
	"mercury/internal/varspec"
)

// textGen makes a published text generator on the fake model and returns it
// with a visitor that calls it through its API key.
func textGen(t *testing.T, e *env, prompt string, vars []varspec.Spec) (*Assistant, Visitor) {
	t.Helper()
	ctx := context.Background()
	cred := e.connect(t)
	a, err := e.svc.CreateTextGenerator(ctx, e.orbit, e.owner, TextGenInput{Name: "Slogans", Description: "Short slogans", Icon: "✍"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := a.Config
	cfg.Prompt, cfg.Variables, cfg.CredentialID, cfg.Model = prompt, vars, cred.ID, "echo-1"
	if a, err = e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Slogans", cfg); err != nil {
		t.Fatal(err)
	}
	if a, err = e.svc.Publish(ctx, e.orbit, e.owner, a.ID, ""); err != nil {
		t.Fatal(err)
	}
	_, secret, err := e.svc.CreateAPIKey(ctx, e.orbit, e.owner, a.ID, "k")
	if err != nil {
		t.Fatal(err)
	}
	return a, APIVisitor(secret, "tester")
}

func noop(string, string) error { return nil }
func noText(string) error       { return nil }

func TestTextGeneratorConfig(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a, err := e.svc.CreateTextGenerator(ctx, e.orbit, e.owner, TextGenInput{Name: "Slogans", Description: "d", Icon: "✍"})
	if err != nil {
		t.Fatal(err)
	}
	if a.Config.Kind != KindCompletion || a.Config.Completion == nil || a.Config.Profile == nil || a.Config.Profile.Icon != "✍" || a.Config.HistoryTokens != 0 {
		t.Fatalf("created: %+v", a.Config)
	}
	plain, _ := e.svc.CreateAssistant(ctx, e.orbit, e.owner, "Plain")
	agent, _ := e.svc.CreateAgent(ctx, e.orbit, e.owner, AgentInput{Name: "Scout"})

	// Filters: each kind sees only its own.
	all, _ := e.svc.ListAssistants(ctx, e.orbit, e.owner)
	for kind, want := range map[string]string{"completion": a.ID, "agent": agent.ID, "assistant": plain.ID} {
		got := FilterKind(all, kind)
		if len(got) != 1 || got[0].ID != want {
			t.Errorf("kind %s: %v", kind, got)
		}
	}
	if list, _ := e.svc.ListTextGenerators(ctx, e.orbit, e.owner); len(list) != 1 || list[0].ID != a.ID {
		t.Fatalf("list: %v", list)
	}
	if list, _ := e.svc.ListAgents(ctx, e.orbit, e.owner); len(list) != 1 || list[0].ID != agent.ID {
		t.Fatalf("agents: %v", list)
	}

	cfg := a.Config
	cfg.Prompt = "Write a slogan for {{product}} in a {{tone}} tone."
	cfg.Variables = []varspec.Spec{
		{Name: "product", Label: "Product", Required: true},
		{Name: "tone", Type: "select", Options: []string{"fun", "serious"}, Default: "fun"},
	}
	cfg.Completion = &Completion{MainVariable: "product"}
	// Things a text generator cannot have are dropped, not kept.
	cfg.Agent = Agent{Skills: []string{"x"}, MaxSteps: 3}
	cfg.HistoryTokens = 4000
	cfg.Knowledge.AsTool = true
	cfg.Greeting = "hi"
	got, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Slogans", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got.Config.Agent.MaxSteps != 0 || len(got.Config.Agent.Skills) != 0 || got.Config.HistoryTokens != 0 || got.Config.Knowledge.AsTool || got.Config.Greeting != "" {
		t.Fatalf("not single-shot: %+v", got.Config)
	}
	if len(got.VariableSpecs) != 2 || got.VariableSpecs[1].Default != "fun" {
		t.Fatalf("form: %+v", got.VariableSpecs)
	}

	// A main variable must exist in the prompt; a select needs options.
	bad := got.Config
	bad.Completion = &Completion{MainVariable: "nope"}
	var ve *identity.ValidationError
	if _, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Slogans", bad); !errors.As(err, &ve) || ve.Field != "completion.main_variable" {
		t.Fatalf("bad main variable: %v", err)
	}
	bad = got.Config
	bad.Variables = []varspec.Spec{{Name: "tone", Type: "select"}}
	if _, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Slogans", bad); err == nil {
		t.Fatal("a select without options was accepted")
	}
	// An older client that drops the completion block must not lose the kind.
	bare := got.Config
	bare.Kind, bare.Completion = "", nil
	if back, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Slogans", bare); err != nil || back.Config.Kind != KindCompletion || back.Config.Completion == nil {
		t.Fatalf("kind lost: %+v %v", back, err)
	}
	// Other kinds do not take the block.
	pc := plain.Config
	pc.Completion = &Completion{}
	if _, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, plain.ID, "Plain", pc); !errors.As(err, &ve) || ve.Field != "completion" {
		t.Fatalf("assistant with completion block: %v", err)
	}

	// MainVariable falls back to the first text field.
	if m := MainVariable(Config{}, []varspec.Spec{{Name: "n", Type: "number"}, {Name: "body", Type: "paragraph"}}); m != "body" {
		t.Fatalf("main variable: %q", m)
	}
	if m := MainVariable(Config{}, nil); m != "" {
		t.Fatalf("no fields: %q", m)
	}

	// Publishing needs a prompt.
	empty, _ := e.svc.CreateTextGenerator(ctx, e.orbit, e.owner, TextGenInput{Name: "Blank"})
	cred := e.connect(t)
	c := empty.Config
	c.CredentialID, c.Model = cred.ID, "echo-1"
	e.svc.UpdateAssistant(ctx, e.orbit, e.owner, empty.ID, "Blank", c)
	if _, err := e.svc.Publish(ctx, e.orbit, e.owner, empty.ID, ""); !errors.As(err, &ve) || ve.Field != "prompt" {
		t.Fatalf("publish without a prompt: %v", err)
	}
}

func TestTextGeneratorRun(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a, v := textGen(t, e, "Write a slogan for {{product}} in a {{tone}} tone.", []varspec.Spec{
		{Name: "product", Required: true},
		{Name: "tone", Type: "select", Options: []string{"fun", "serious"}, Default: "fun"},
	})
	info, err := e.svc.AppInfo(ctx, v)
	if err != nil || info.Mode != "completion" || info.MainVariable != "product" || len(info.VariableSpecs) != 2 {
		t.Fatalf("info: %+v %v", info, err)
	}

	var got string
	var started int
	res, err := e.svc.AppComplete(ctx, v, ChatInput{Inputs: map[string]string{"product": "tea"}},
		func(string, string) error { started++; return nil }, func(d string) error { got += d; return nil })
	if err != nil || res.Status != "done" || started != 1 {
		t.Fatalf("run: %+v %v", res, err)
	}
	// The template is the user's message, with the default filled in; no system text.
	want := "Write a slogan for tea in a fun tone."
	if got != "echo: "+want || res.Answer != "" && res.Answer != got {
		t.Fatalf("streamed %q", got)
	}
	msgs := e.llm.last["messages"].([]any)
	if len(msgs) != 1 || msgs[0].(map[string]any)["role"] != "user" {
		t.Fatalf("request: %v", msgs)
	}

	// A second run has no memory of the first.
	res2, err := e.svc.AppComplete(ctx, v, ChatInput{Inputs: map[string]string{"product": "coffee", "tone": "serious"}}, noop, noText)
	if err != nil || res2.ConversationID == res.ConversationID {
		t.Fatalf("second: %+v %v", res2, err)
	}
	if msgs := e.llm.last["messages"].([]any); len(msgs) != 1 || !strings.Contains(msgs[0].(map[string]any)["content"].(string), "coffee in a serious tone") {
		t.Fatalf("second request: %v", msgs)
	}

	// The log keeps the form values as the question, the source and the rating.
	convs, _ := e.svc.AppConversations(ctx, v)
	if len(convs) != 2 {
		t.Fatalf("conversations: %v", convs)
	}
	m, _ := e.svc.AppMessages(ctx, v, res.ConversationID)
	if len(m) != 1 || m[0].Answer != "echo: "+want || !strings.Contains(m[0].Query, "product: tea") {
		t.Fatalf("messages: %+v", m)
	}
	var source string
	e.db.R.QueryRow(`SELECT source FROM conversations WHERE id = ?`, res.ConversationID).Scan(&source)
	if source != "api" {
		t.Fatalf("source %q", source)
	}

	// Form errors come back as variable errors, before anything is stored.
	var ve *varspec.Error
	if _, err := e.svc.AppComplete(ctx, v, ChatInput{Inputs: map[string]string{"tone": "fun"}}, noop, noText); !errors.As(err, &ve) || ve.Code != "missing_variable" || ve.Field != "product" {
		t.Fatalf("missing: %v", err)
	}
	if _, err := e.svc.AppComplete(ctx, v, ChatInput{Inputs: map[string]string{"product": "x", "tone": "sad"}}, noop, noText); !errors.As(err, &ve) || ve.Code != "invalid_variable" {
		t.Fatalf("invalid: %v", err)
	}
	if convs, _ = e.svc.AppConversations(ctx, v); len(convs) != 2 {
		t.Fatalf("a refused run left a conversation: %d", len(convs))
	}

	// More like this: the earlier answer goes with the request; a stranger's message is not found.
	res3, err := e.svc.AppComplete(ctx, v, ChatInput{Inputs: map[string]string{"product": "tea"}, VariationOf: res.MessageID}, noop, noText)
	if err != nil {
		t.Fatal(err)
	}
	sent := e.llm.last["messages"].([]any)[0].(map[string]any)["content"].(string)
	if !strings.Contains(sent, want) || !strings.Contains(sent, "<earlier_result>\necho: "+want) || e.llm.last["temperature"] == nil {
		t.Fatalf("variation request: %q temp=%v", sent, e.llm.last["temperature"])
	}
	_ = res3
	if _, err := e.svc.AppComplete(ctx, APIVisitor(secretOf(t, e, a), "stranger"), ChatInput{Inputs: map[string]string{"product": "tea"}, VariationOf: res.MessageID}, noop, noText); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("variation of another user's message: %v", err)
	}

	// The console runs the draft; a plain assistant refuses to be a generator.
	cres, err := e.svc.Complete(ctx, e.orbit, e.owner, a.ID, ChatInput{Inputs: map[string]string{"product": "ink"}}, noop, noText)
	if err != nil || cres.Status != "done" {
		t.Fatalf("console: %+v %v", cres, err)
	}
	plain, _ := e.svc.CreateAssistant(ctx, e.orbit, e.owner, "Plain")
	if _, err := e.svc.Complete(ctx, e.orbit, e.owner, plain.ID, ChatInput{}, noop, noText); err == nil {
		t.Fatal("a chat assistant ran as a text generator")
	}
}

func secretOf(t *testing.T, e *env, a *Assistant) string {
	t.Helper()
	_, secret, err := e.svc.CreateAPIKey(context.Background(), e.orbit, e.owner, a.ID, "second")
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

// ---- batch ----

var batchSpecs = []varspec.Spec{
	{Name: "product", Required: true},
	{Name: "tone", Type: "select", Options: []string{"fun", "serious"}, Default: "fun"},
	{Name: "count", Type: "number"},
}

func TestParseBatchCSV(t *testing.T) {
	cols, rows, err := ParseBatchCSV(batchSpecs, []byte("\xef\xbb\xbfProduct, TONE ,notes\r\ntea,serious,x\r\n\r\n\"cof,fee\",,y\r\n"))
	if err != nil || strings.Join(cols, "|") != "product|tone" || len(rows) != 2 || rows[0]["tone"] != "serious" || rows[1]["product"] != "cof,fee" {
		t.Fatalf("parse: %v %v %v", cols, rows, err)
	}
	if _, rows, err = ParseBatchCSV(batchSpecs, []byte("product;count\ntea;3\n")); err != nil || rows[0]["count"] != "3" {
		t.Fatalf("semicolon: %v %v", rows, err)
	}

	big := "product\n" + strings.Repeat("x\n", MaxBatchRows)
	if _, rows, err = ParseBatchCSV(batchSpecs, []byte(big)); err != nil || len(rows) != MaxBatchRows {
		t.Fatalf("200 rows: %d %v", len(rows), err)
	}
	for name, c := range map[string]struct{ data, reason string }{
		"too many":       {big + "x\n", "too_many_rows"},
		"empty":          {"  \n", "empty"},
		"no header":      {"foo,bar\n1,2\n", "no_columns"},
		"missing column": {"tone\nfun\n", "missing_column"},
		"duplicate":      {"product,Product\na,b\n", "duplicate_column"},
		"header only":    {"product\n", "no_rows"},
		"bad quote":      {"product\n\"open\n", "bad_csv"},
		"binary":         {"product\n\x00\x01\n", "bad_csv"},
		"too large":      {"product\n" + strings.Repeat("a", MaxBatchCSV), "too_large"},
	} {
		_, _, err := ParseBatchCSV(batchSpecs, []byte(c.data))
		var ve *identity.ValidationError
		if !errors.As(err, &ve) || ve.Field != "file" || ve.Reason != c.reason {
			t.Errorf("%s: %v", name, err)
		}
	}

	// The template parses back with its own header, and the example row is valid.
	tpl := BatchTemplateCSV(batchSpecs)
	cols, rows, err = ParseBatchCSV(batchSpecs, []byte(tpl))
	if err != nil || len(cols) != 3 || rows[0]["tone"] != "fun" || rows[0]["count"] != "1" {
		t.Fatalf("template: %q %v %v", tpl, rows, err)
	}
}

func TestWriteBatchCSV(t *testing.T) {
	var buf bytes.Buffer
	b := &Batch{Columns: []string{"product", "tone"}}
	err := WriteBatchCSV(&buf, b, []BatchRow{
		{Index: 0, Inputs: map[string]string{"product": "=HYPERLINK(1)", "tone": "fun"}, Status: RowDone, Answer: "line 1\nline \"2\""},
		{Index: 1, Inputs: map[string]string{"product": "tea"}, Status: RowFailed, Error: "provider_error"},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"\xef\xbb\xbfproduct,tone,result,status,error", "'=HYPERLINK(1)", `"line 1` + "\r\n" + `line ""2"""`, "tea,,,failed,provider_error"} {
		if !strings.Contains(out, want) {
			t.Errorf("csv lacks %q:\n%s", want, out)
		}
	}
}

func waitBatch(t *testing.T, e *env, v Visitor, id string, want string) *BatchProgress {
	t.Helper()
	for i := 0; i < 200; i++ {
		p, err := e.svc.AppBatch(context.Background(), v, id, true)
		if err != nil {
			t.Fatal(err)
		}
		if p.Status == want {
			return p
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("batch did not reach %s", want)
	return nil
}

func TestBatchRun(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a, v := textGen(t, e, "Slogan for {{product}} ({{tone}}, {{count}})", batchSpecs)

	cols, rows, err := ParseBatchCSV(batchSpecs, []byte("product,tone,count\ntea,fun,1\ncoffee,serious,\nmilk,sad,2\nbread,,x\n"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.svc.StartBatch(ctx, v, "leads.csv", cols, rows)
	if err != nil || b.Total != 4 || b.Status != BatchRunning {
		t.Fatalf("start: %+v %v", b, err)
	}
	p := waitBatch(t, e, v, b.ID, BatchDone)
	if p.Done != 4 || p.Failed != 2 || len(p.Rows) != 4 {
		t.Fatalf("progress: %+v", p.Batch)
	}
	// Two rows ran; two did not fit their field and say so.
	if p.Rows[0].Status != RowDone || p.Rows[0].Answer != "echo: Slogan for tea (fun, 1)" || p.Rows[0].Message == "" {
		t.Fatalf("row 0: %+v", p.Rows[0])
	}
	if p.Rows[1].Status != RowDone || p.Rows[1].Answer != "echo: Slogan for coffee (serious, )" {
		t.Fatalf("row 1: %+v", p.Rows[1])
	}
	if p.Rows[2].Status != RowFailed || !strings.Contains(p.Rows[2].Error, "tone") || p.Rows[3].Status != RowFailed || !strings.Contains(p.Rows[3].Error, "count") {
		t.Fatalf("bad rows: %+v %+v", p.Rows[2], p.Rows[3])
	}
	// Every answer is a run in the app's logs, from this visitor.
	convs, _ := e.svc.AppConversations(ctx, v)
	if len(convs) != 2 {
		t.Fatalf("runs: %d", len(convs))
	}
	// The progress view cuts long answers; the export does not.
	short, _ := e.svc.AppBatch(ctx, v, b.ID, false)
	if short.Rows[0].Answer == "" {
		t.Fatal("no excerpt")
	}
	if list, _ := e.svc.AppBatches(ctx, v); len(list) != 1 || list[0].ID != b.ID {
		t.Fatalf("batches: %v", list)
	}
	// Another visitor cannot read it.
	if _, err := e.svc.AppBatch(ctx, APIVisitor(secretOf(t, e, a), "stranger"), b.ID, false); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("stranger: %v", err)
	}
}

func TestBatchLimitsAndStop(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	_, v := textGen(t, e, "Slogan for {{product}}", []varspec.Spec{{Name: "product", Required: true}})

	if _, err := e.svc.StartBatch(ctx, v, "x.csv", []string{"product"}, nil); err == nil {
		t.Fatal("an empty batch started")
	}
	tooMany := make([]map[string]string, MaxBatchRows+1)
	for i := range tooMany {
		tooMany[i] = map[string]string{"product": "p"}
	}
	if _, err := e.svc.StartBatch(ctx, v, "x.csv", []string{"product"}, tooMany); err == nil {
		t.Fatal("more than the limit started")
	}

	// A slow model: the batch can be stopped, and a second one waits for the first.
	gate := make(chan struct{})
	e.llm.mu.Lock()
	e.llm.hold = gate
	e.llm.mu.Unlock()
	rows := make([]map[string]string, 10)
	for i := range rows {
		rows[i] = map[string]string{"product": "p"}
	}
	b, err := e.svc.StartBatch(ctx, v, "slow.csv", []string{"product"}, rows)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.StartBatch(ctx, v, "again.csv", []string{"product"}, rows[:1]); !errors.Is(err, ErrBatchBusy) {
		t.Fatalf("second batch: %v", err)
	}
	if err := e.svc.AppStopBatch(ctx, v, b.ID); err != nil {
		t.Fatal(err)
	}
	close(gate)
	p := waitBatch(t, e, v, b.ID, BatchStopped)
	ran := 0
	for _, r := range p.Rows {
		if r.Status == RowPending || r.Status == RowRunning {
			t.Fatalf("row left open: %+v", r)
		}
		if r.Status == RowDone {
			ran++
		}
	}
	if ran >= len(rows) {
		t.Fatalf("stop did not stop anything: %d rows ran", ran)
	}
	// With the first finished, the visitor can start the next.
	if b2, err := e.svc.StartBatch(ctx, v, "again.csv", []string{"product"}, rows[:1]); err != nil {
		t.Fatal(err)
	} else {
		waitBatch(t, e, v, b2.ID, BatchDone)
	}
}

func TestBatchInterruptedByRestart(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a, v := textGen(t, e, "Slogan for {{product}}", []varspec.Spec{{Name: "product", Required: true}})
	// A batch row set left "running" by a process that died.
	now := time.Now().UnixMilli()
	e.db.W.Exec(`INSERT INTO completion_batches(id, orbit_id, assistant_id, end_user, source, file_name, status, total, columns_json, created_at)
		VALUES ('dead', ?, ?, 'api:tester', 'api', 'x.csv', 'running', 2, '["product"]', ?)`, e.orbit, a.ID, now)
	e.db.W.Exec(`INSERT INTO completion_batch_rows(batch_id, idx, inputs_json, status) VALUES ('dead', 0, '{"product":"a"}', 'pending'), ('dead', 1, '{"product":"b"}', 'running')`)
	p, err := e.svc.AppBatch(ctx, v, "dead", false)
	if err != nil || p.Status != BatchInterrupted || p.Rows[0].Status != RowStopped || p.Rows[1].Status != RowStopped {
		t.Fatalf("interrupted: %+v %v", p, err)
	}
	// It no longer blocks a new batch.
	b, err := e.svc.StartBatch(ctx, v, "n.csv", []string{"product"}, []map[string]string{{"product": "z"}})
	if err != nil {
		t.Fatal(err)
	}
	waitBatch(t, e, v, b.ID, BatchDone)
}

// A batch that finished a moment after it was read as running is reported as
// what it became, not as interrupted: the run leaves the registry only after
// it has saved its final status.
func TestBatchFinishedWhileReadIsNotInterrupted(t *testing.T) {
	e := setup(t)
	a, _ := textGen(t, e, "Slogan for {{product}}", []varspec.Spec{{Name: "product", Required: true}})
	now := time.Now().UnixMilli()
	e.db.W.Exec(`INSERT INTO completion_batches(id, orbit_id, assistant_id, end_user, source, file_name, status, total, columns_json, created_at)
		VALUES ('late', ?, ?, 'api:tester', 'api', 'x.csv', 'stopped', 2, '["product"]', ?)`, e.orbit, a.ID, now)
	e.db.W.Exec(`INSERT INTO completion_batch_rows(batch_id, idx, inputs_json, status) VALUES ('late', 0, '{"product":"a"}', 'done'), ('late', 1, '{"product":"b"}', 'stopped')`)
	// The reader saw "running" before the run saved "stopped" and left the registry.
	stale := &Batch{ID: "late", Status: BatchRunning}
	if err := e.svc.settleBatch(context.Background(), stale); err != nil {
		t.Fatal(err)
	}
	if stale.Status != BatchStopped {
		t.Fatalf("status %q, want stopped", stale.Status)
	}
}

// ---- resume, console, per-key limit ----

func TestBatchResumeRunsOnlyTheRest(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a, v := textGen(t, e, "Slogan for {{product}}", []varspec.Spec{{Name: "product", Required: true}})
	now := time.Now().UnixMilli()
	// A batch cut off by a restart: one row done, one refused by the form, two not finished.
	e.db.W.Exec(`INSERT INTO completion_batches(id, orbit_id, assistant_id, end_user, source, file_name, status, total, done, failed, columns_json, created_at)
		VALUES ('cut', ?, ?, 'api:tester', 'api', 'x.csv', 'running', 4, 2, 1, '["product"]', ?)`, e.orbit, a.ID, now)
	e.db.W.Exec(`INSERT INTO completion_batch_rows(batch_id, idx, inputs_json, status, answer) VALUES
		('cut', 0, '{"product":"a"}', 'done', 'kept answer'),
		('cut', 1, '{"product":""}', 'failed', ''),
		('cut', 2, '{"product":"c"}', 'pending', ''),
		('cut', 3, '{"product":"d"}', 'running', '')`)
	p, err := e.svc.AppBatch(ctx, v, "cut", false)
	if err != nil || p.Status != BatchInterrupted {
		t.Fatalf("interrupted: %+v %v", p, err)
	}
	p, err = e.svc.AppResumeBatch(ctx, v, "cut")
	if err != nil || p.Status != BatchRunning {
		t.Fatalf("resume: %+v %v", p, err)
	}
	p = waitBatch(t, e, v, "cut", BatchDone)
	if p.Done != 4 || p.Failed != 1 {
		t.Fatalf("counts: %+v", p.Batch)
	}
	if p.Rows[0].Answer != "kept answer" || p.Rows[0].Status != RowDone {
		t.Fatalf("a finished row ran again: %+v", p.Rows[0])
	}
	if p.Rows[1].Status != RowFailed {
		t.Fatalf("a refused row was run: %+v", p.Rows[1])
	}
	if p.Rows[2].Answer != "echo: Slogan for c" || p.Rows[3].Answer != "echo: Slogan for d" {
		t.Fatalf("the rest: %+v %+v", p.Rows[2], p.Rows[3])
	}
	// Only the two unfinished rows were run: two conversations.
	if convs, _ := e.svc.AppConversations(ctx, v); len(convs) != 2 {
		t.Fatalf("runs: %d", len(convs))
	}
	// A finished batch has nothing to resume; another end user cannot resume it.
	if _, err := e.svc.AppResumeBatch(ctx, v, "cut"); !errors.Is(err, ErrNothingToResume) {
		t.Fatalf("resume a finished batch: %v", err)
	}
	if _, err := e.svc.AppResumeBatch(ctx, APIVisitor(secretOf(t, e, a), "stranger"), "cut"); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("stranger resumes: %v", err)
	}
}

func TestBatchResumeAfterStop(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	_, v := textGen(t, e, "Slogan for {{product}}", []varspec.Spec{{Name: "product", Required: true}})
	gate := make(chan struct{})
	e.llm.mu.Lock()
	e.llm.hold = gate
	e.llm.mu.Unlock()
	rows := make([]map[string]string, 8)
	for i := range rows {
		rows[i] = map[string]string{"product": "p"}
	}
	b, err := e.svc.StartBatch(ctx, v, "slow.csv", []string{"product"}, rows)
	if err != nil {
		t.Fatal(err)
	}
	// A running batch cannot be resumed.
	if _, err := e.svc.AppResumeBatch(ctx, v, b.ID); !errors.Is(err, ErrNothingToResume) {
		t.Fatalf("resume while running: %v", err)
	}
	if err := e.svc.AppStopBatch(ctx, v, b.ID); err != nil {
		t.Fatal(err)
	}
	close(gate)
	waitBatch(t, e, v, b.ID, BatchStopped)
	if _, err := e.svc.AppResumeBatch(ctx, v, b.ID); err != nil {
		t.Fatal(err)
	}
	p := waitBatch(t, e, v, b.ID, BatchDone)
	if p.Done != 8 {
		t.Fatalf("after resume: %+v", p.Batch)
	}
	for _, r := range p.Rows {
		if r.Status != RowDone {
			t.Fatalf("row left: %+v", r)
		}
	}
}

func TestBatchLimitIsPerKey(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a, v := textGen(t, e, "Slogan for {{product}}", []varspec.Spec{{Name: "product", Required: true}})
	gate := make(chan struct{})
	e.llm.mu.Lock()
	e.llm.hold = gate
	e.llm.mu.Unlock()
	rows := []map[string]string{{"product": "p"}}
	if _, err := e.svc.StartBatch(ctx, v, "one.csv", []string{"product"}, rows); err != nil {
		t.Fatal(err)
	}
	// The same key, another end user: refused, because the limit is the key's.
	same := Visitor{keyHash: v.keyHash, user: "api:other"}
	if _, err := e.svc.StartBatch(ctx, same, "two.csv", []string{"product"}, rows); !errors.Is(err, ErrBatchBusy) {
		t.Fatalf("same key, other user: %v", err)
	}
	// Another key of the app is its own allowance.
	other := APIVisitor(secretOf(t, e, a), "tester")
	b, err := e.svc.StartBatch(ctx, other, "three.csv", []string{"product"}, rows)
	if err != nil {
		t.Fatalf("other key: %v", err)
	}
	close(gate)
	waitBatch(t, e, other, b.ID, BatchDone)
}

func TestConsoleBatchRunsTheDraft(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a, v := textGen(t, e, "Slogan for {{product}}", []varspec.Spec{{Name: "product", Required: true}})
	// The draft changes after publishing; the console batch runs the draft.
	cfg := a.Config
	cfg.Prompt = "DRAFT slogan for {{product}}"
	if _, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Slogans", cfg); err != nil {
		t.Fatal(err)
	}
	specs, err := e.svc.ConsoleBatchForm(ctx, e.orbit, e.owner, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	cols, rows, err := ParseBatchCSV(specs, []byte("product\ntea\ncoffee\n"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.svc.ConsoleStartBatch(ctx, e.orbit, e.owner, a.ID, "c.csv", cols, rows)
	if err != nil {
		t.Fatal(err)
	}
	var p *BatchProgress
	for i := 0; i < 200; i++ {
		if p, err = e.svc.ConsoleBatch(ctx, e.orbit, e.owner, a.ID, b.ID, true); err != nil {
			t.Fatal(err)
		}
		if p.Status != BatchRunning {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if p.Status != BatchDone || p.Rows[0].Answer != "echo: DRAFT slogan for tea" {
		t.Fatalf("console batch: %+v", p)
	}
	// The logs mark the source as console, and the published version was not touched.
	var source string
	if err := e.db.R.QueryRow(`SELECT source FROM completion_batches WHERE id = ?`, b.ID).Scan(&source); err != nil || source != "console" {
		t.Fatalf("batch source %q %v", source, err)
	}
	var n int
	e.db.R.QueryRow(`SELECT COUNT(*) FROM conversations WHERE assistant_id = ? AND source = 'console' AND account_id = ?`, a.ID, e.owner).Scan(&n)
	if n != 2 {
		t.Fatalf("console runs in the logs: %d", n)
	}
	if convs, _ := e.svc.AppConversations(ctx, v); len(convs) != 0 {
		t.Fatalf("the API user sees console runs: %d", len(convs))
	}
	if list, err := e.svc.ConsoleBatches(ctx, e.orbit, e.owner, a.ID); err != nil || len(list) != 1 {
		t.Fatalf("list: %v %v", list, err)
	}
	// Resume of a finished batch: nothing to do.
	if _, err := e.svc.ConsoleResumeBatch(ctx, e.orbit, e.owner, a.ID, b.ID); !errors.Is(err, ErrNothingToResume) {
		t.Fatalf("resume: %v", err)
	}

	// A viewer cannot start or read batches; another member sees none of them.
	viewer, err := e.ids.Register(ctx, identity.RegisterInput{Email: "vi@mercury.test", Password: "long enough", Name: "Vi"}, identity.ClientMeta{})
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := e.ids.CreateInvite(ctx, e.orbit, e.owner, "vi@mercury.test", identity.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.ids.AcceptInvite(ctx, token, viewer.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ConsoleBatches(ctx, e.orbit, viewer.Account.ID, a.ID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer: %v", err)
	}
	if _, err := e.svc.ConsoleStartBatch(ctx, e.orbit, viewer.Account.ID, a.ID, "c.csv", cols, rows); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer start: %v", err)
	}
}

func TestSlowBatchPersistsResult(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	_, v := textGen(t, e, "Slogan for {{product}}", []varspec.Spec{{Name: "product", Required: true}})
	gate := make(chan struct{})
	e.llm.mu.Lock()
	e.llm.hold = gate
	e.llm.mu.Unlock()
	b, err := e.svc.StartBatch(ctx, v, "slow.csv", []string{"product"}, []map[string]string{{"product": "tea"}})
	if err != nil {
		close(gate)
		t.Fatal(err)
	}
	time.Sleep(11 * time.Second)
	close(gate)
	p := waitBatch(t, e, v, b.ID, BatchDone)
	if p.Done != 1 || p.Rows[0].Status != RowDone || p.Rows[0].Answer != "echo: Slogan for tea" {
		t.Fatalf("progress: %+v, rows: %+v", p.Batch, p.Rows)
	}
}

func TestBatchIsVisibleAndStoppableFromAnotherInstance(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	_, v := textGen(t, e, "Slogan for {{product}}", []varspec.Spec{{Name: "product", Required: true}})
	gate := make(chan struct{})
	defer close(gate)
	e.llm.mu.Lock()
	e.llm.hold = gate
	e.llm.mu.Unlock()
	rows := []map[string]string{{"product": "tea"}}
	b, err := e.svc.StartBatch(ctx, v, "slow.csv", []string{"product"}, rows)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.svc.AppStopBatch(ctx, v, b.ID) }()
	other := New(e.db, e.svc.keys, e.ids, e.svc.client, nil)
	p, err := other.AppBatch(ctx, v, b.ID, false)
	if err != nil || p.Status != BatchRunning {
		t.Fatalf("other API instance: %+v %v", p, err)
	}
	if _, err := other.StartBatch(ctx, v, "another.csv", []string{"product"}, rows); !errors.Is(err, ErrBatchBusy) {
		t.Fatalf("second batch: %v", err)
	}
	if err := other.AppStopBatch(ctx, v, b.ID); err != nil {
		t.Fatal(err)
	}
	p = waitBatch(t, e, v, b.ID, BatchStopped)
	if p.Rows[0].Status != RowStopped {
		t.Fatalf("row: %+v", p.Rows[0])
	}
}

func TestPublishValidatesDraftUnderWriteLock(t *testing.T) {
	e := setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	a, _ := textGen(t, e, "first version", nil)
	a.Config.Prompt = "valid new template"
	a, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, a.Name, a.Config)
	if err != nil {
		t.Fatal(err)
	}
	a.Config.Prompt = ""
	raw, err := json.Marshal(a.Config)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := e.db.W.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	// Limit the writer pool so Publish has to wait behind the concurrent edit
	// on PostgreSQL as well as SQLite.
	limit := e.db.W.Stats().MaxOpenConnections
	e.db.W.SetMaxOpenConns(1)
	defer e.db.W.SetMaxOpenConns(limit)
	before := e.db.W.Stats().WaitCount
	result := make(chan error, 1)
	go func() {
		_, err := e.svc.Publish(ctx, e.orbit, e.owner, a.ID, "")
		result <- err
	}()
	for e.db.W.Stats().WaitCount == before {
		select {
		case err := <-result:
			t.Fatalf("publish returned before waiting on the writer: %v", err)
		case <-ctx.Done():
			t.Fatal("publish did not reach the write transaction")
		case <-time.After(5 * time.Millisecond):
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE assistants SET config_json = ? WHERE id = ?`, string(raw), a.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err == nil || !strings.Contains(err.Error(), "write the prompt template first") {
		t.Fatalf("publish should reject the edited draft: %v", err)
	}
	versions, err := e.svc.ListVersions(ctx, e.orbit, e.owner, a.ID)
	if err != nil || len(versions) != 1 || !versions[0].Live {
		t.Fatalf("live version changed: %v, %v", versions, err)
	}
}

func TestBatchRetentionIncludesActiveRuns(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a, visitor := textGen(t, e, "Slogan for {{product}}", []varspec.Spec{{Name: "product", Required: true}})
	other := APIVisitor(secretOf(t, e, a), "tester")
	rows := []map[string]string{{"product": "tea"}}
	gate := make(chan struct{})
	e.llm.mu.Lock()
	e.llm.hold = gate
	e.llm.mu.Unlock()
	defer func() {
		if gate != nil {
			close(gate)
		}
	}()
	batch, err := e.svc.StartBatch(ctx, visitor, "slow.csv", []string{"product"}, rows)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.W.ExecContext(ctx, `UPDATE completion_batches SET created_at = 1 WHERE id = ?`, batch.ID); err != nil {
		t.Fatal(err)
	}
	for i := range maxBatchesKept {
		if _, err := e.db.W.ExecContext(ctx, `INSERT INTO completion_batches(id, orbit_id, assistant_id, end_user, source, file_name, status, total, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, newID(), e.orbit, a.ID, visitor.user, "api", "finished.csv", BatchDone, 1, i+2); err != nil {
			t.Fatal(err)
		}
	}
	newBatch, err := e.svc.StartBatch(ctx, other, "new.csv", []string{"product"}, rows)
	if err != nil {
		t.Fatal(err)
	}
	p, err := e.svc.AppBatch(ctx, visitor, batch.ID, false)
	if err != nil || p.Status != BatchRunning {
		t.Fatalf("old active run was not retained: %+v %v", p, err)
	}
	list, err := e.svc.AppBatches(ctx, visitor)
	if err != nil || len(list) != maxBatchesKept+1 || list[len(list)-1].ID != batch.ID {
		t.Fatalf("active run missing from history: %+v %v", list, err)
	}
	close(gate)
	gate = nil
	waitBatch(t, e, visitor, batch.ID, BatchDone)
	waitBatch(t, e, other, newBatch.ID, BatchDone)
}

func TestBatchTemplatePreservesCaseDistinctFields(t *testing.T) {
	specs := []varspec.Spec{{Name: "topic", Required: true, Default: "lower"}, {Name: "Topic", Required: true, Default: "upper"}}
	columns, rows, err := ParseBatchCSV(specs, []byte(BatchTemplateCSV(specs)))
	if err != nil || len(columns) != 2 || len(rows) != 1 || rows[0]["topic"] != "lower" || rows[0]["Topic"] != "upper" {
		t.Fatalf("cannot import own template: %v, %v, %v", columns, rows, err)
	}
	if _, _, err := ParseBatchCSV(specs, []byte("TOPIC\nexample\n")); err == nil || !strings.Contains(err.Error(), "exact capitalization") {
		t.Fatalf("ambiguous header: %v", err)
	}
}
