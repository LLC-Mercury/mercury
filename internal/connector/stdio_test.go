package connector

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mercury/internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The tests run this very binary as the local MCP server: with
// MERCURY_TEST_HELPER=mcp set it speaks MCP on stdin/stdout instead of testing.
func TestMain(m *testing.M) {
	switch os.Getenv("MERCURY_TEST_HELPER") {
	case "mcp":
		helperMCP()
		os.Exit(0)
	case "sleep":
		helperBeat()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// helperBeat writes a heartbeat file until it is killed.
func helperBeat() {
	path := os.Getenv("MERCURY_TEST_BEAT")
	for i := 0; ; i++ {
		os.WriteFile(path, []byte(fmt.Sprint(i)), 0o600)
		time.Sleep(30 * time.Millisecond)
	}
}

func helperMCP() {
	out := bufio.NewWriter(os.Stdout)
	reply := func(id json.RawMessage, result any) {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
		out.Write(append(b, '\n'))
		out.Flush()
	}
	text := func(s string) any {
		return map[string]any{"content": []map[string]any{{"type": "text", "text": s}}}
	}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 1<<16), 4<<20)
	for sc.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil || len(m.ID) == 0 {
			continue
		}
		switch m.Method {
		case "initialize":
			out.WriteString("this line is not JSON and must be ignored\n")
			reply(m.ID, map[string]any{"protocolVersion": mcpProtocol, "capabilities": map[string]any{"tools": map[string]any{}}})
		case "tools/list":
			var tools []map[string]any
			for _, n := range []string{"echo", "getenv", "crash", "slow", "spawn"} {
				tools = append(tools, map[string]any{"name": n, "description": n, "inputSchema": map[string]any{"type": "object"}})
			}
			reply(m.ID, map[string]any{"tools": tools})
		case "tools/call":
			arg, _ := m.Params.Arguments["v"].(string)
			switch m.Params.Name {
			case "echo":
				reply(m.ID, text("echo:"+arg))
			case "getenv":
				reply(m.ID, text("["+os.Getenv(arg)+"]"))
			case "crash":
				fmt.Fprintln(os.Stderr, "boom: cannot continue, token="+os.Getenv("API_TOKEN"))
				os.Exit(3)
			case "slow":
				time.Sleep(3 * time.Second)
				reply(m.ID, text("slow done"))
			case "spawn":
				c := exec.Command(os.Args[0])
				c.Env = append(os.Environ(), "MERCURY_TEST_HELPER=sleep")
				if err := c.Start(); err != nil {
					reply(m.ID, text("spawn failed"))
					continue
				}
				reply(m.ID, text("spawned"))
			}
		}
	}
}

func stdioService(t *testing.T, opt StdioOptions) *Service {
	t.Helper()
	s, _ := setup(t, false)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	opt.Enabled = true
	if opt.Commands == nil {
		opt.Commands = []string{exe}
	}
	if opt.Dir == "" {
		opt.Dir = filepath.Join(t.TempDir(), "work")
	}
	s.stdio = newStdioPool(opt, nil)
	return s
}

func helperInput(env map[string]string) Input {
	exe, _ := os.Executable()
	e := map[string]string{"MERCURY_TEST_HELPER": "mcp"}
	for k, v := range env {
		e[k] = v
	}
	return Input{Kind: KindMCPStdio, Name: "Local", Config: Config{Command: exe, Args: []string{"-test.run=^$"}}, Env: e}
}

func callTool(t *testing.T, s *Service, id, tool, v string) (Output, error) {
	t.Helper()
	return callToolCtx(t, context.Background(), s, id, tool, v)
}

func callToolCtx(t *testing.T, ctx context.Context, s *Service, id, tool, v string) (Output, error) {
	t.Helper()
	tools, err := s.Bind(ctx, "o1", []Ref{{Connector: id, Tools: []string{tool}}})
	if err != nil || len(tools) != 1 {
		t.Fatalf("bind %s: %v (%d tools)", tool, err, len(tools))
	}
	args, _ := json.Marshal(map[string]string{"v": v})
	return tools[0].Run(ctx, args)
}

func TestStdioOffByDefault(t *testing.T) {
	s, _ := setup(t, false)
	if s.StdioInfo().Enabled {
		t.Fatal("local servers on by default")
	}
	_, err := s.Create(context.Background(), "o1", "admin", helperInput(nil))
	if err == nil || !strings.Contains(err.Error(), "turned off") {
		t.Fatalf("created with stdio off: %v", err)
	}
}

func TestStdioOnlyAllowedCommands(t *testing.T) {
	s := stdioService(t, StdioOptions{})
	in := helperInput(nil)
	in.Config.Command = "/bin/sh"
	if _, err := s.Create(context.Background(), "o1", "admin", in); err == nil || !strings.Contains(err.Error(), "allows") {
		t.Fatalf("command off the list accepted: %v", err)
	}
	if _, err := s.Create(context.Background(), "o1", "editor", helperInput(nil)); err == nil {
		t.Fatal("an editor created a local server")
	}
	exe, _ := os.Executable()
	if info := s.StdioInfo(); !info.Enabled || len(info.Commands) != 1 || info.Commands[0] != exe {
		t.Fatalf("info: %+v", info)
	}
	// Removing a command from the list stops connectors that use it.
	c, err := s.Create(context.Background(), "o1", "admin", helperInput(nil))
	if err != nil {
		t.Fatal(err)
	}
	s.stdio.opt.Commands = []string{"/bin/other"}
	if _, err := callTool(t, s, c.ID, "echo", "x"); err == nil || !strings.Contains(err.Error(), "no longer allows") {
		t.Fatalf("run after removal: %v", err)
	}
}

func TestStdioListsAndCallsTools(t *testing.T) {
	t.Setenv("MERCURY_MASTER_KEY", "server-secret-must-not-leak")
	s := stdioService(t, StdioOptions{})
	c, err := s.Create(context.Background(), "o1", "admin", helperInput(map[string]string{"API_TOKEN": "tok-12345678"}))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Tools) != 5 || c.Tools[0].Name != "echo" {
		t.Fatalf("tools: %+v", c.Tools)
	}
	if c.Config.URL != "" || c.Config.Auth != "none" || len(c.Config.EnvNames) != 2 || c.SecretHint != "" {
		t.Fatalf("config: %+v hint=%q", c.Config, c.SecretHint)
	}
	if raw, _ := json.Marshal(c); strings.Contains(string(raw), "tok-12345678") {
		t.Fatal("env value in the connector JSON")
	}
	if out, err := callTool(t, s, c.ID, "echo", "hi"); err != nil || out.Text != "echo:hi" {
		t.Fatalf("echo: %q %v", out.Text, err)
	}
	// The tenant's variable arrives; the server's own do not, and the value is hidden in output.
	if out, _ := callTool(t, s, c.ID, "getenv", "API_TOKEN"); out.Text != "[[secret]]" {
		t.Fatalf("API_TOKEN: %q", out.Text)
	}
	if out, _ := callTool(t, s, c.ID, "getenv", "MERCURY_MASTER_KEY"); out.Text != "[]" {
		t.Fatalf("the server's secret reached the process: %q", out.Text)
	}
	var enc []byte
	s.db.R.QueryRow(`SELECT enc_auth FROM connectors WHERE id = ?`, c.ID).Scan(&enc)
	if len(enc) == 0 || strings.Contains(string(enc), "tok-12345678") {
		t.Fatal("env not sealed")
	}
	if s.stdio.count() != 1 {
		t.Fatalf("processes: %d", s.stdio.count())
	}
}

func TestStdioEnvRules(t *testing.T) {
	s := stdioService(t, StdioOptions{})
	for _, name := range []string{"PATH", "LD_PRELOAD", "NODE_OPTIONS", "1BAD", "has space"} {
		in := helperInput(map[string]string{name: "x"})
		if _, err := s.Create(context.Background(), "o1", "admin", in); err == nil {
			t.Errorf("env %q accepted", name)
		}
	}
}

func TestStdioCrashShowsStderrAndRestartsWithBackoff(t *testing.T) {
	// The race detector slows the calls below past a short back-off, so it is longer there.
	backoff := testenv.Scale(150*time.Millisecond, 10)
	s := stdioService(t, StdioOptions{Backoff: backoff})
	c, err := s.Create(context.Background(), "o1", "admin", helperInput(map[string]string{"API_TOKEN": "tok-12345678"}))
	if err != nil {
		t.Fatal(err)
	}
	_, err = callTool(t, s, c.ID, "crash", "")
	if err == nil || !strings.Contains(err.Error(), "boom: cannot continue") {
		t.Fatalf("crash error: %v", err)
	}
	if strings.Contains(err.Error(), "tok-12345678") {
		t.Fatalf("secret in the stderr text: %v", err)
	}
	// Right after, the server is in back-off: a clear refusal, no new process.
	_, err = callTool(t, s, c.ID, "echo", "x")
	var f *Failure
	if !errors.As(err, &f) || f.Code != "stdio_crashed" || !strings.Contains(f.Detail, "trying again") {
		t.Fatalf("during back-off: %v", err)
	}
	time.Sleep(backoff + 100*time.Millisecond)
	if out, err := callTool(t, s, c.ID, "echo", "again"); err != nil || out.Text != "echo:again" {
		t.Fatalf("after back-off: %q %v", out.Text, err)
	}
}

func TestStdioIdleShutdown(t *testing.T) {
	s := stdioService(t, StdioOptions{Idle: 200 * time.Millisecond})
	c, err := s.Create(context.Background(), "o1", "admin", helperInput(nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callTool(t, s, c.ID, "echo", "a"); err != nil {
		t.Fatal(err)
	}
	if s.stdio.count() != 1 {
		t.Fatalf("processes: %d", s.stdio.count())
	}
	deadline := time.Now().Add(3 * time.Second)
	for s.stdio.count() != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if s.stdio.count() != 0 {
		t.Fatal("idle process not stopped")
	}
	if out, err := callTool(t, s, c.ID, "echo", "b"); err != nil || out.Text != "echo:b" {
		t.Fatalf("restart after idle: %q %v", out.Text, err)
	}
}

func TestStdioProcessCap(t *testing.T) {
	s := stdioService(t, StdioOptions{Max: 1})
	ctx := context.Background()
	a, err := s.Create(ctx, "o1", "admin", helperInput(nil))
	if err != nil {
		t.Fatal(err)
	}
	in := helperInput(nil)
	in.Name = "Second"
	b, err := s.Create(ctx, "o1", "admin", in) // check starts and replaces the idle process
	if err != nil {
		t.Fatal(err)
	}
	if s.stdio.count() != 1 {
		t.Fatalf("processes: %d", s.stdio.count())
	}
	// Keep b busy; a cannot start because the cap is full of busy processes.
	done := make(chan struct{})
	go func() {
		defer close(done)
		cctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		defer cancel()
		callToolCtx(t, cctx, s, b.ID, "slow", "")
	}()
	time.Sleep(300 * time.Millisecond)
	_, err = callTool(t, s, a.ID, "echo", "x")
	var f *Failure
	if !errors.As(err, &f) || f.Code != "stdio_busy" {
		t.Fatalf("over the cap: %v", err)
	}
	<-done
}

func TestStdioRequestTimeoutKeepsProcess(t *testing.T) {
	s := stdioService(t, StdioOptions{})
	c, err := s.Create(context.Background(), "o1", "admin", helperInput(nil))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := callToolCtx(t, ctx, s, c.ID, "slow", ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("slow call: %v", err)
	}
}

func TestStdioKillsProcessTree(t *testing.T) {
	beat := filepath.Join(t.TempDir(), "beat")
	s := stdioService(t, StdioOptions{})
	c, err := s.Create(context.Background(), "o1", "admin", helperInput(map[string]string{"MERCURY_TEST_BEAT": beat}))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := callTool(t, s, c.ID, "spawn", ""); err != nil || out.Text != "spawned" {
		t.Fatalf("spawn: %q %v", out.Text, err)
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(beat); err != nil {
		t.Fatalf("the grandchild did not start: %v", err)
	}
	s.Close() // shutdown ends the whole tree
	time.Sleep(300 * time.Millisecond)
	a, _ := os.ReadFile(beat)
	time.Sleep(400 * time.Millisecond)
	b, _ := os.ReadFile(beat)
	if string(a) != string(b) {
		t.Fatalf("the grandchild is still running (%s -> %s)", a, b)
	}
}

func TestStdioChangedEnvRestarts(t *testing.T) {
	s := stdioService(t, StdioOptions{})
	ctx := context.Background()
	c, err := s.Create(ctx, "o1", "admin", helperInput(map[string]string{"API_TOKEN": "first-value-1"}))
	if err != nil {
		t.Fatal(err)
	}
	up := helperInput(map[string]string{"API_TOKEN": "second-value-2"})
	if _, err := s.Update(ctx, "o1", "admin", c.ID, up); err != nil {
		t.Fatal(err)
	}
	if out, _ := callTool(t, s, c.ID, "getenv", "API_TOKEN"); out.Text != "[[secret]]" {
		t.Fatalf("getenv: %q", out.Text)
	}
	// Renaming keeps the stored environment.
	rn := helperInput(nil)
	rn.Env, rn.Name = nil, "Renamed"
	got, err := s.Update(ctx, "o1", "admin", c.ID, rn)
	if err != nil || len(got.Config.EnvNames) != 2 {
		t.Fatalf("rename: %v %+v", err, got.Config.EnvNames)
	}
	// A new command must not inherit the old environment.
	exe, _ := os.Executable()
	s.stdio.opt.Commands = []string{exe, "other"}
	bad := helperInput(nil)
	bad.Env = nil
	bad.Config.Command = "other"
	if _, err := s.Update(ctx, "o1", "admin", c.ID, bad); err == nil {
		t.Fatal("environment followed a new command")
	}
}
