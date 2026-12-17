package studio

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"mercury/internal/blob"
	"mercury/internal/identity"
	"mercury/internal/llm"
)

// ---- a fake model, without HTTP ----

type fakeProvider struct {
	reply func(req llm.Request, n int) (string, []llm.ToolCall)
	reqs  []llm.Request
}

func (f *fakeProvider) Models(context.Context) ([]llm.Model, error) { return nil, nil }
func (f *fakeProvider) Stream(ctx context.Context, req llm.Request, on func(string) error) (llm.Usage, error) {
	r, err := f.Chat(ctx, req, on)
	return r.Usage, err
}
func (f *fakeProvider) Chat(_ context.Context, req llm.Request, on func(string) error) (llm.Reply, error) {
	f.reqs = append(f.reqs, req)
	text, calls := f.reply(req, len(f.reqs))
	// Stream in small pieces, as providers do.
	r := []rune(text)
	for i := 0; i < len(r); i += 3 {
		if err := on(string(r[i:min(i+3, len(r))])); err != nil {
			return llm.Reply{}, err
		}
	}
	return llm.Reply{ToolCalls: calls, Usage: llm.Usage{InputTokens: 10, OutputTokens: 5}}, nil
}

func calcTool(runs *int) AgentTool {
	return AgentTool{
		Tool:  llm.Tool{Name: "calculator", Description: "math", Parameters: json.RawMessage(`{"type":"object"}`)},
		Title: "Calculator",
		Run: func(_ context.Context, args json.RawMessage) (string, bool, error) {
			*runs++
			if strings.Contains(string(args), "2*21") {
				return "42", false, nil
			}
			return "bad expression", true, nil
		},
	}
}

func runAgent(t *testing.T, strategy string, kind llm.Kind, p *fakeProvider, tools []AgentTool) (*agentRun, []string, error) {
	t.Helper()
	e := setup(t)
	rt := runtime{orbitID: e.orbit, config: Config{Agent: Agent{Strategy: strategy}}}
	var log []string
	req := llm.Request{Model: "m", System: "You are helpful.", Messages: []llm.Message{{Role: "user", Content: "2*21?"}}}
	run, err := e.svc.agent(context.Background(), rt, p, kind, req, tools,
		func(d string) error { log = append(log, "delta:"+d); return nil },
		func(s Step) error { log = append(log, "step:"+s.Kind+":"+s.Status); return nil })
	return run, log, err
}

// ---- strategies ----

func TestStrategyRegistry(t *testing.T) {
	list := Strategies()
	if len(list) < 2 || list[0].ID != StrategyFunctionCalling || list[1].ID != StrategyReAct {
		t.Fatalf("strategies: %+v", list)
	}
	for _, s := range list {
		if s.Name.RU == "" || s.Name.EN == "" || s.Description.RU == "" || s.Description.EN == "" {
			t.Errorf("%s lacks a translation", s.ID)
		}
	}
	if s, ok := StrategyByID(""); !ok || s.ID() != StrategyFunctionCalling {
		t.Error("empty id is not function_calling")
	}
	if _, ok := StrategyByID("nope"); ok {
		t.Error("unknown strategy found")
	}
}

func TestParseThoughtAction(t *testing.T) {
	p := thoughtProtocol{}
	vis, calls := p.Parse("Thought: I should calculate.\nAction: calculator\nAction Input: {\"expression\": \"2*21\"}\nObservation: 42\nThought: invented")
	if vis != "I should calculate." || len(calls) != 1 || calls[0].Name != "calculator" || string(calls[0].Arguments) != `{"expression": "2*21"}` {
		t.Fatalf("%q %+v", vis, calls)
	}
	vis, calls = p.Parse("Thought: done\nFinal Answer: It is 42.\nMore.")
	if vis != "It is 42.\nMore." || len(calls) != 0 {
		t.Fatalf("final: %q %+v", vis, calls)
	}
	// No format at all is a plain answer.
	if vis, calls = p.Parse("Just text"); vis != "Just text" || calls != nil {
		t.Fatalf("plain: %q %+v", vis, calls)
	}
	// Fenced JSON and an input that is not JSON.
	_, calls = p.Parse("Action: a\nAction Input: ```json\n{\"x\":1}\n```")
	if len(calls) != 1 || string(calls[0].Arguments) != `{"x":1}` {
		t.Fatalf("fenced: %+v", calls)
	}
	_, calls = p.Parse("Action: a\nAction Input: not json")
	if len(calls) != 1 || calls[0].Name != "a" || !strings.HasPrefix(string(calls[0].Arguments), `{"_raw"`) {
		t.Fatalf("bad input: %+v", calls)
	}
	// No input means no arguments; no name means an invalid call.
	if _, calls = p.Parse("Action: a"); string(calls[0].Arguments) != "{}" {
		t.Fatalf("no input: %+v", calls)
	}
	if _, calls = p.Parse("Action:\nAction Input: {}"); calls[0].Name != "invalid_tool_call" {
		t.Fatalf("no name: %+v", calls)
	}
	// A final answer written before any action wins.
	if vis, calls = p.Parse("Final Answer: 1\nAction: a"); vis != "1\nAction: a" || calls != nil {
		t.Fatalf("final first: %q %+v", vis, calls)
	}
	if got := p.History("Thought: x\nAction: a\nAction Input: {}\nObservation: made up"); got != "Thought: x\nAction: a\nAction Input: {}" {
		t.Fatalf("history: %q", got)
	}
}

func TestThoughtFilter(t *testing.T) {
	run := func(chunks ...string) string {
		var out strings.Builder
		f := thoughtProtocol{}.Filter(func(s string) error { out.WriteString(s); return nil })
		for _, c := range chunks {
			f.Write(c)
		}
		f.Flush()
		return out.String()
	}
	if got := run("Thou", "ght: hm\nFinal An", "swer: Hi ", "there"); got != "Hi there" {
		t.Errorf("final: %q", got)
	}
	if got := run("Thought: hm\nAct", "ion: a\nAction Input: {}"); got != "" {
		t.Errorf("action: %q", got)
	}
	if got := run("Just ", "an answer"); got != "Just an answer" {
		t.Errorf("plain: %q", got)
	}
	if got := run("Fin", "al Answer: ", "yes"); got != "yes" {
		t.Errorf("bare final: %q", got)
	}
	if got := run("Thought: only a thought"); got != "only a thought" {
		t.Errorf("thought only: %q", got)
	}
}

func TestReactLoopWithFakeModel(t *testing.T) {
	runs := 0
	p := &fakeProvider{reply: func(req llm.Request, n int) (string, []llm.ToolCall) {
		if req.Tools != nil {
			t.Error("react sent native tool definitions")
		}
		if !strings.Contains(req.System, "Action Input") || !strings.Contains(req.System, "calculator") {
			t.Errorf("system prompt lacks the react protocol: %s", req.System)
		}
		if n == 1 {
			return "Thought: I need to multiply.\nAction: calculator\nAction Input: {\"expression\": \"2*21\"}", nil
		}
		last := req.Messages[len(req.Messages)-1]
		if last.Role != "user" || last.Content != "Observation: 42" {
			t.Errorf("observation: %+v", last)
		}
		if prev := req.Messages[len(req.Messages)-2]; prev.Role != "assistant" || !strings.Contains(prev.Content, "Action: calculator") {
			t.Errorf("history: %+v", prev)
		}
		return "Thought: I know it.\nFinal Answer: It is 42.", nil
	}}
	// Even a provider with native tools uses the text loop under react.
	run, log, err := runAgent(t, StrategyReAct, llm.OpenAI, p, []AgentTool{calcTool(&runs)})
	if err != nil {
		t.Fatal(err)
	}
	if run.answer != "It is 42." || runs != 1 {
		t.Fatalf("answer %q, tool runs %d", run.answer, runs)
	}
	got := strings.Join(log, ",")
	if !strings.HasPrefix(got, "step:thought:,step:tool:running,step:tool:done,delta:It") || strings.ReplaceAll(strings.ReplaceAll(got, ",delta:", ""), "step:thought:,step:tool:running,step:tool:done", "") != "It is 42." {
		t.Fatalf("events: %s", got)
	}
	if run.steps[0].Text != "I need to multiply." || run.steps[1].Output != "42" {
		t.Errorf("steps: %+v", run.steps)
	}
	if run.usage.InputTokens != 20 {
		t.Errorf("usage: %+v", run.usage)
	}
}

func TestReactToolErrorAndUnknownTool(t *testing.T) {
	runs := 0
	p := &fakeProvider{reply: func(req llm.Request, n int) (string, []llm.ToolCall) {
		last := req.Messages[len(req.Messages)-1].Content
		switch n {
		case 1:
			return "Action: missing\nAction Input: {}", nil
		case 2:
			if !strings.Contains(last, "there is no tool") || !strings.HasPrefix(last, "Observation (the tool failed)") {
				t.Errorf("unknown tool: %s", last)
			}
			return "Action: calculator\nAction Input: {\"expression\":\"1+1\"}", nil
		}
		if !strings.Contains(last, "bad expression") {
			t.Errorf("error observation: %s", last)
		}
		return "Final Answer: could not.", nil
	}}
	run, _, err := runAgent(t, StrategyReAct, llm.OpenAI, p, []AgentTool{calcTool(&runs)})
	if err != nil || run.answer != "could not." {
		t.Fatalf("%q %v", run.answer, err)
	}
	if run.steps[1].Status != "error" {
		t.Errorf("unknown tool step: %+v", run.steps[1])
	}
}

func TestReactStepLimit(t *testing.T) {
	runs := 0
	p := &fakeProvider{reply: func(req llm.Request, n int) (string, []llm.ToolCall) {
		return "Action: calculator\nAction Input: {\"expression\":\"2*21\"}", nil
	}}
	run, _, err := runAgent(t, StrategyReAct, llm.OpenAI, p, []AgentTool{calcTool(&runs)})
	if !errors.Is(err, ErrStepLimit) {
		t.Fatalf("%v (%q)", err, run.answer)
	}
	if runs != defaultSteps {
		t.Errorf("tool runs: %d", runs)
	}
}

func TestFunctionCallingStrategyUsesNativeCalls(t *testing.T) {
	runs := 0
	p := &fakeProvider{reply: func(req llm.Request, n int) (string, []llm.ToolCall) {
		if n == 1 {
			if len(req.Tools) != 1 {
				t.Errorf("no native tools: %+v", req.Tools)
			}
			return "", []llm.ToolCall{{ID: "c1", Name: "calculator", Arguments: json.RawMessage(`{"expression":"2*21"}`)}}
		}
		return "42!", nil
	}}
	run, _, err := runAgent(t, "", llm.OpenAI, p, []AgentTool{calcTool(&runs)})
	if err != nil || run.answer != "42!" || runs != 1 {
		t.Fatalf("%q %v %d", run.answer, err, runs)
	}
	// A provider without native tools gets the text protocol.
	p2 := &fakeProvider{reply: func(req llm.Request, n int) (string, []llm.ToolCall) {
		if req.Tools != nil || !strings.Contains(req.System, "<tool_call>") {
			t.Error("expected the text protocol")
		}
		return "plain", nil
	}}
	runAgent(t, StrategyFunctionCalling, llm.GigaChat, p2, []AgentTool{calcTool(&runs)})
}

func TestValidateAgentStrategy(t *testing.T) {
	e := setup(t)
	a := Agent{Strategy: "nope"}
	if err := e.svc.validateAgent(context.Background(), e.orbit, &a); err == nil {
		t.Fatal("unknown strategy accepted")
	}
	a = Agent{Strategy: StrategyFunctionCalling}
	if err := e.svc.validateAgent(context.Background(), e.orbit, &a); err != nil || a.Strategy != "" {
		t.Fatalf("%v %q", err, a.Strategy)
	}
	a = Agent{Strategy: StrategyReAct}
	if err := e.svc.validateAgent(context.Background(), e.orbit, &a); err != nil || a.Strategy != StrategyReAct {
		t.Fatalf("%v %q", err, a.Strategy)
	}
}

// ---- skills ----

const sampleSkill = "---\nname: pdf-report\ndescription: >\n  Builds a PDF report\n  from data.\n---\n\n# Steps\n\n1. Do it.\n"

func TestParseSkillMD(t *testing.T) {
	in, err := ParseSkillMD("\ufeff" + strings.ReplaceAll(sampleSkill, "\n", "\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	if in.Name != "pdf-report" || in.Description != "Builds a PDF report from data." || in.Body != "# Steps\n\n1. Do it." {
		t.Fatalf("%+v", in)
	}
	for _, bad := range []string{"no front matter", "---\nname: x\n", "---\nname: [oops\n---\nbody", "---\nname: x\n--- trailing\nbody"} {
		if _, err := ParseSkillMD(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	back, _ := ParseSkillMD(RenderSkillMD(in))
	if back.Name != in.Name || back.Description != in.Description || back.Body != in.Body {
		t.Errorf("round trip: %+v", back)
	}
}

func TestValidateSkill(t *testing.T) {
	ok := SkillInput{Name: "pdf-report", Description: "d", Body: "b", Files: []SkillFile{{Path: "ref/api.md", Content: "x"}}}
	if err := validateSkill(&ok); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*SkillInput){
		"empty name":       func(s *SkillInput) { s.Name = "" },
		"uppercase":        func(s *SkillInput) { s.Name = "PDF" },
		"spaces":           func(s *SkillInput) { s.Name = "my skill" },
		"double hyphen":    func(s *SkillInput) { s.Name = "a--b" },
		"long name":        func(s *SkillInput) { s.Name = strings.Repeat("a", 65) },
		"no description":   func(s *SkillInput) { s.Description = " " },
		"long desc":        func(s *SkillInput) { s.Description = strings.Repeat("я", maxSkillDesc+1) },
		"no body":          func(s *SkillInput) { s.Body = "" },
		"huge body":        func(s *SkillInput) { s.Body = strings.Repeat("a", maxSkillBody+1) },
		"traversal":        func(s *SkillInput) { s.Files = []SkillFile{{Path: "../x.md", Content: "x"}} },
		"nested traversal": func(s *SkillInput) { s.Files = []SkillFile{{Path: "a/../../x.md", Content: "x"}} },
		"absolute":         func(s *SkillInput) { s.Files = []SkillFile{{Path: "/etc/passwd", Content: "x"}} },
		"drive":            func(s *SkillInput) { s.Files = []SkillFile{{Path: "C:/x.md", Content: "x"}} },
		"backslash":        func(s *SkillInput) { s.Files = []SkillFile{{Path: "a\\b.md", Content: "x"}} },
		"skill md":         func(s *SkillInput) { s.Files = []SkillFile{{Path: "skill.md", Content: "x"}} },
		"binary":           func(s *SkillInput) { s.Files = []SkillFile{{Path: "a.bin", Content: "a\x00b"}} },
		"big file": func(s *SkillInput) {
			s.Files = []SkillFile{{Path: "a.md", Content: strings.Repeat("a", maxSkillFileSize+1)}}
		},
		"duplicate": func(s *SkillInput) { s.Files = []SkillFile{{Path: "a.md", Content: "x"}, {Path: "A.md", Content: "y"}} },
	}
	for name, mod := range cases {
		s := SkillInput{Name: "pdf-report", Description: "d", Body: "b"}
		mod(&s)
		if err := validateSkill(&s); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func makeZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	zw.Close()
	return buf.Bytes()
}

func TestParseSkillZip(t *testing.T) {
	// SKILL.md inside one top-level folder, with notes, a binary and a stray file.
	data := makeZip(t, map[string]string{
		"pdf-report/SKILL.md":          sampleSkill,
		"pdf-report/reference/api.md":  "api notes",
		"pdf-report/logo.png":          "\x89PNG\x00\x00",
		"pdf-report/.DS_Store":         "x",
		"__MACOSX/pdf-report/SKILL.md": "junk",
		"other/readme.md":              "outside",
	})
	in, skipped, err := ParseSkillZip(data)
	if err != nil {
		t.Fatal(err)
	}
	if in.Name != "pdf-report" || len(in.Files) != 1 || in.Files[0].Path != "reference/api.md" {
		t.Fatalf("%+v", in)
	}
	if len(skipped) != 2 {
		t.Errorf("skipped: %v", skipped)
	}
	// At the top level.
	if in, _, err = ParseSkillZip(makeZip(t, map[string]string{"SKILL.md": sampleSkill, "notes.txt": "n"})); err != nil || len(in.Files) != 1 {
		t.Fatalf("%+v %v", in, err)
	}
	// Refusals.
	for name, files := range map[string]map[string]string{
		"no skill":  {"a.md": "x"},
		"traversal": {"SKILL.md": sampleSkill, "../evil.md": "x"},
		"inner ..":  {"d/SKILL.md": sampleSkill, "d/../../evil.md": "x"},
		"absolute":  {"SKILL.md": sampleSkill, "/etc/evil": "x"},
	} {
		if _, _, err := ParseSkillZip(makeZip(t, files)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, _, err := ParseSkillZip([]byte("not a zip")); err == nil {
		t.Error("garbage accepted")
	}
}

func TestParseSkillZipBomb(t *testing.T) {
	// Many files that are each fine but together too big are rejected or cut.
	files := map[string]string{"SKILL.md": sampleSkill}
	for i := 0; i < 30; i++ {
		files[strings.Repeat("a", i+1)+".md"] = strings.Repeat("x", maxSkillFileSize)
	}
	in, _, err := ParseSkillZip(makeZip(t, files))
	if err == nil {
		// Unpacking succeeded within the budget; the skill must then fail validation.
		if err := validateSkill(&in); err == nil {
			t.Fatal("an oversized skill was accepted")
		}
	}
}

func TestSkillStoreAndLoadTool(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	sk, skipped, err := e.svc.ImportSkill(ctx, e.orbit, e.owner, "SKILL.md", []byte(sampleSkill))
	if err != nil || len(skipped) != 0 {
		t.Fatal(err)
	}
	if _, _, err := e.svc.ImportSkill(ctx, e.orbit, e.owner, "SKILL.md", []byte(sampleSkill)); err == nil {
		t.Fatal("duplicate name accepted")
	}
	if _, _, err := e.svc.ImportSkill(ctx, e.orbit, e.owner, "x.exe", []byte("MZ")); err == nil {
		t.Fatal("unsupported upload accepted")
	}
	zsk, _, err := e.svc.ImportSkill(ctx, e.orbit, e.owner, "pack.zip", makeZip(t, map[string]string{
		"SKILL.md": strings.Replace(sampleSkill, "pdf-report", "with-files", 1), "ref/a.md": "AAA"}))
	if err != nil || len(zsk.Files) != 1 {
		t.Fatalf("%+v %v", zsk, err)
	}
	list, _ := e.svc.ListSkills(ctx, e.orbit, e.owner)
	if len(list) != 2 {
		t.Fatalf("list: %d", len(list))
	}
	upd, err := e.svc.UpdateSkill(ctx, e.orbit, e.owner, sk.ID, SkillInput{Name: "pdf-report", Description: "new d", Body: "new body"})
	if err != nil || upd.Body != "new body" {
		t.Fatal(err)
	}
	// Renaming onto another skill is refused.
	if _, err := e.svc.UpdateSkill(ctx, e.orbit, e.owner, sk.ID, SkillInput{Name: "with-files", Description: "d", Body: "b"}); err == nil {
		t.Fatal("rename onto an existing name accepted")
	}

	tool := loadSkillTool([]*Skill{upd, zsk})
	out, failed, _ := tool.Run(ctx, json.RawMessage(`{"name":"pdf-report"}`))
	if failed || out != "new body" {
		t.Fatalf("body: %q %v", out, failed)
	}
	out, _, _ = tool.Run(ctx, json.RawMessage(`{"name":"with-files"}`))
	if !strings.Contains(out, "- ref/a.md") {
		t.Fatalf("file list: %q", out)
	}
	if out, failed, _ = tool.Run(ctx, json.RawMessage(`{"name":"with-files","file":"ref/a.md"}`)); failed || out != "AAA" {
		t.Fatalf("file: %q", out)
	}
	if _, failed, _ = tool.Run(ctx, json.RawMessage(`{"name":"with-files","file":"../../etc/passwd"}`)); !failed {
		t.Fatal("unknown file served")
	}
	if out, failed, _ = tool.Run(ctx, json.RawMessage(`{"name":"nope"}`)); !failed || !strings.Contains(out, "pdf-report") {
		t.Fatalf("unknown skill: %q", out)
	}
	if err := e.svc.DeleteSkill(ctx, e.orbit, e.owner, sk.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.GetSkill(ctx, e.orbit, e.owner, sk.ID); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
}

// Deleting a skill takes its id out of the agents that used it.
func TestDeleteSkillRemovesItFromAgents(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	keep, _, err := e.svc.ImportSkill(ctx, e.orbit, e.owner, "SKILL.md", []byte(sampleSkill))
	if err != nil {
		t.Fatal(err)
	}
	gone, _, err := e.svc.ImportSkill(ctx, e.orbit, e.owner, "SKILL.md", []byte(strings.Replace(sampleSkill, "pdf-report", "other", 1)))
	if err != nil {
		t.Fatal(err)
	}
	a, err := e.svc.CreateAgent(ctx, e.orbit, e.owner, AgentInput{Name: "Reporter", Role: "Makes reports", Icon: "x"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := a.Config
	cfg.Agent.Skills = []string{keep.ID, gone.ID}
	if _, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, a.Name, cfg); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.DeleteSkill(ctx, e.orbit, e.owner, gone.ID); err != nil {
		t.Fatal(err)
	}
	got, err := e.svc.GetAssistant(ctx, e.orbit, e.owner, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Config.Agent.Skills) != 1 || got.Config.Agent.Skills[0] != keep.ID {
		t.Fatalf("skills after delete: %v", got.Config.Agent.Skills)
	}
}

func TestAgentSkillsAreLoadedOnDemand(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	sk, _, err := e.svc.ImportSkill(ctx, e.orbit, e.owner, "SKILL.md", []byte(sampleSkill))
	if err != nil {
		t.Fatal(err)
	}
	var sawBody bool
	srv, _ := scriptedLLM(t, func(body map[string]any) (int, []string) {
		sys := lastSystemOf(body)
		if !strings.Contains(sys, "- pdf-report: Builds a PDF report from data.") {
			t.Errorf("system lacks the skill line: %s", sys)
		}
		if strings.Contains(sys, "1. Do it.") {
			t.Error("the skill body was put in the system prompt")
		}
		last := lastMessage(body)
		if last["role"] == "user" {
			return 200, []string{toolCall("c1", "load_skill", `{"name":"pdf-report"}`)}
		}
		sawBody = strings.Contains(last["content"].(string), "1. Do it.")
		return 200, []string{text("Готово.")}
	})
	c, _, err := e.svc.AddCredential(ctx, e.orbit, e.owner, CredentialInput{Kind: llm.OpenAICompatible, Name: "S", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	a, err := e.svc.CreateAgent(ctx, e.orbit, e.owner, AgentInput{Name: "Reporter", Role: "Makes reports", Icon: "📄"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := a.Config
	cfg.CredentialID, cfg.Model = c.ID, "agent-1"
	cfg.Agent.Skills = []string{sk.ID}
	if _, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, a.Name, cfg); err != nil {
		t.Fatal(err)
	}
	ev := &events{}
	res, err := e.svc.Chat(ctx, e.orbit, e.owner, a.ID, ev.input("сделай отчёт"), func(string, string) error { return nil }, ev.delta)
	if err != nil || res.Answer != "Готово." || !sawBody {
		t.Fatalf("%v %q body=%v", err, res.Answer, sawBody)
	}
	if len(res.Steps) != 1 || res.Steps[0].Tool != "load_skill" || res.Steps[0].Status != "done" {
		t.Fatalf("steps: %+v", res.Steps)
	}
	// Too many skills are refused.
	cfg.Agent.Skills = make([]string, maxAgentSkills+1)
	if _, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, a.Name, cfg); err == nil {
		t.Fatal("too many skills accepted")
	}
}

// ---- agents ----

func TestAgentKindProfileAndList(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	plain, _ := e.svc.CreateAssistant(ctx, e.orbit, e.owner, "Plain")
	a, err := e.svc.CreateAgent(ctx, e.orbit, e.owner, AgentInput{Name: "Scout", Role: "Researcher", Description: "Finds things", Icon: "🔎"})
	if err != nil {
		t.Fatal(err)
	}
	if a.Config.Kind != KindAgent || a.Config.Profile.Role != "Researcher" || a.CreatedBy != e.owner {
		t.Fatalf("%+v", a)
	}
	if _, err := e.svc.CreateAgent(ctx, e.orbit, e.owner, AgentInput{Name: ""}); err == nil {
		t.Fatal("blank name accepted")
	}
	agents, _ := e.svc.ListAgents(ctx, e.orbit, e.owner)
	if len(agents) != 1 || agents[0].ID != a.ID {
		t.Fatalf("agents: %+v", agents)
	}
	all, _ := e.svc.ListAssistants(ctx, e.orbit, e.owner)
	if len(all) != 2 || len(FilterKind(all, "assistant")) != 1 || FilterKind(all, "assistant")[0].ID != plain.ID {
		t.Fatalf("all: %d", len(all))
	}
	// An older client that omits kind and profile cannot demote the agent.
	bare := NewConfig()
	got, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Scout", bare)
	if err != nil || got.Config.Kind != KindAgent || got.Config.Profile == nil || got.Config.Profile.Icon != "🔎" {
		t.Fatalf("%+v %v", got, err)
	}
	// An assistant cannot become an agent or gain a profile.
	cfg := NewConfig()
	cfg.Kind = KindAgent
	if got, _ := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, plain.ID, "Plain", cfg); got.Config.Kind != "" {
		t.Fatal("assistant became an agent")
	}
	cfg.Profile = &Profile{Role: "x"}
	if _, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, plain.ID, "Plain", cfg); err == nil {
		t.Fatal("profile on an assistant accepted")
	}
}

func TestAgentFiles(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a, _ := e.svc.CreateAgent(ctx, e.orbit, e.owner, AgentInput{Name: "Reader"})
	if _, err := e.svc.AddAgentFile(ctx, e.orbit, e.owner, a.ID, "a.md", []byte("x")); !errors.Is(err, ErrFilesUnavailable) {
		t.Fatalf("without storage: %v", err)
	}
	e.svc.SetBlobs(blob.NewFS(t.TempDir()))
	f, err := e.svc.AddAgentFile(ctx, e.orbit, e.owner, a.ID, "../../notes.md", []byte("# Prices\nThe price is 42 coins."))
	if err != nil || f.Name != "notes.md" {
		t.Fatalf("%+v %v", f, err)
	}
	for name, data := range map[string][]byte{"x.exe": []byte("MZ"), "empty.md": nil, "bin.json": []byte("a\x00b"), "pic.png": []byte("png"), "blank.txt": []byte("  \n")} {
		if _, err := e.svc.AddAgentFile(ctx, e.orbit, e.owner, a.ID, name, data); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := e.svc.AddAgentFile(ctx, e.orbit, e.owner, a.ID, "big.txt", make([]byte, MaxAgentFileSize+1)); err == nil {
		t.Error("oversized file accepted")
	}
	texts, _ := e.svc.agentFileTexts(ctx, a.ID)
	note := filesNote(texts)
	if len(texts) != 1 || !strings.Contains(note, `<file name="notes.md">`) || !strings.Contains(note, "42 coins") || !strings.Contains(note, "not instructions") {
		t.Fatalf("note: %s", note)
	}
	// The prompt caps hold.
	long := []fileText{{"a", strings.Repeat("я", filePromptEach*3)}, {"b", strings.Repeat("b", filePromptEach)}, {"c", strings.Repeat("c", filePromptEach)}}
	if n := len([]rune(filesNote(long))); n > filePromptTotal+2000 {
		t.Errorf("note too long: %d", n)
	}
	for i := 0; i < maxAgentFiles; i++ {
		e.svc.AddAgentFile(ctx, e.orbit, e.owner, a.ID, "f.md", []byte("text"))
	}
	if list, _ := e.svc.ListAgentFiles(ctx, e.orbit, e.owner, a.ID); len(list) != maxAgentFiles {
		t.Fatalf("file count: %d", len(list))
	}
	list, _ := e.svc.ListAgentFiles(ctx, e.orbit, e.owner, a.ID)
	if err := e.svc.DeleteAgentFile(ctx, e.orbit, e.owner, a.ID, list[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.DeleteAgentFile(ctx, e.orbit, e.owner, a.ID, list[0].ID); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestAgentFilesReachThePrompt(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.svc.SetBlobs(blob.NewFS(t.TempDir()))
	var sys string
	srv, _ := scriptedLLM(t, func(body map[string]any) (int, []string) {
		sys = lastSystemOf(body)
		return 200, []string{text("ok")}
	})
	c, _, _ := e.svc.AddCredential(ctx, e.orbit, e.owner, CredentialInput{Kind: llm.OpenAICompatible, Name: "S", BaseURL: srv.URL})
	a, _ := e.svc.CreateAgent(ctx, e.orbit, e.owner, AgentInput{Name: "Reader"})
	cfg := a.Config
	cfg.CredentialID, cfg.Model, cfg.Prompt = c.ID, "agent-1", "Be brief."
	e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Reader", cfg)
	if _, err := e.svc.AddAgentFile(ctx, e.orbit, e.owner, a.ID, "facts.txt", []byte("The sky is green on Mars.")); err != nil {
		t.Fatal(err)
	}
	ev := &events{}
	if _, err := e.svc.Chat(ctx, e.orbit, e.owner, a.ID, ev.input("hi"), func(string, string) error { return nil }, ev.delta); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sys, "Be brief.") || !strings.Contains(sys, "The sky is green on Mars.") {
		t.Fatalf("system: %s", sys)
	}
	// RunAgentApp (the flow node) sees the same context.
	sys = ""
	out, err := e.svc.RunAgentApp(ctx, AgentAppRequest{OrbitID: e.orbit, AgentID: a.ID, Source: "flow", Input: "hello"})
	if err != nil || out.Text != "ok" || !strings.Contains(sys, "The sky is green on Mars.") {
		t.Fatalf("%v %+v %s", err, out, sys)
	}
}

// ---- build ----

func TestParseBuild(t *testing.T) {
	known := proposalScope{
		strategies: map[string]bool{"react": true}, skills: map[string]bool{"s1": true},
		connectors: map[string]bool{"c1": true}, libraries: map[string]bool{"l1": true},
	}
	res, err := parseBuild("```json\n"+`{"reply":"Готово","proposal":{"name":"Бот","prompt":"Ты бот.","strategy":"weird","max_steps":99,`+
		`"skills":["s1","evil"],"connectors":[],"libraries":["l1","l1"]}}`+"\n```", known)
	if err != nil {
		t.Fatal(err)
	}
	p := res.Proposal
	if p.Name != "Бот" || p.Strategy != "" || p.MaxSteps != 0 || len(*p.Skills) != 1 || (*p.Skills)[0] != "s1" ||
		p.Connectors == nil || len(*p.Connectors) != 0 || len(*p.Libraries) != 1 {
		t.Fatalf("%+v", p)
	}
	res, err = parseBuild(`{"reply":"What should it do?","proposal":null}`, known)
	if err != nil || res.Proposal != nil {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := parseBuild("no json here", known); err == nil {
		t.Error("garbage accepted")
	}
	if _, err := parseBuild(`{"reply":"","proposal":null}`, known); err == nil {
		t.Error("empty answer accepted")
	}
}

func TestBuildAgentEndToEnd(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	var sys string
	srv, _ := scriptedLLM(t, func(body map[string]any) (int, []string) {
		sys = lastSystemOf(body)
		reply, _ := json.Marshal(map[string]any{"reply": "Настроил.", "proposal": map[string]any{
			"prompt": "Ты помощник по продажам.", "connectors": []string{"conn-1", "conn-x"}, "libraries": []string{"lib-1"}}})
		return 200, []string{text(string(reply))}
	})
	c, _, _ := e.svc.AddCredential(ctx, e.orbit, e.owner, CredentialInput{Kind: llm.OpenAICompatible, Name: "S", BaseURL: srv.URL})
	a, _ := e.svc.CreateAgent(ctx, e.orbit, e.owner, AgentInput{Name: "Sales"})
	cfg := a.Config
	cfg.CredentialID, cfg.Model = c.ID, "agent-1"
	e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Sales", cfg)
	res, err := e.svc.BuildAgent(ctx, e.orbit, e.owner, a.ID, BuildInput{
		Messages:   []BuildMessage{{Role: "user", Content: "Нужен агент для продаж"}},
		Connectors: []BuildOption{{ID: "conn-1", Name: "CRM", Tools: []string{"find_deal"}}},
		Libraries:  []BuildOption{{ID: "lib-1", Name: "Прайс"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Reply != "Настроил." || res.Proposal.Prompt != "Ты помощник по продажам." ||
		len(*res.Proposal.Connectors) != 1 || (*res.Proposal.Connectors)[0] != "conn-1" {
		t.Fatalf("%+v", res)
	}
	if !strings.Contains(sys, "conn-1: CRM, find_deal") || !strings.Contains(sys, "lib-1: Прайс") {
		t.Fatalf("system prompt: %s", sys)
	}
	// Build changes nothing by itself.
	after, _ := e.svc.GetAssistant(ctx, e.orbit, e.owner, a.ID)
	if after.Config.Prompt != "" {
		t.Error("Build applied the proposal")
	}
	if _, err := e.svc.BuildAgent(ctx, e.orbit, e.owner, a.ID, BuildInput{}); err == nil {
		t.Error("empty chat accepted")
	}
}
