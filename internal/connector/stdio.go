package connector

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Local MCP servers: a process started by Mercury that speaks line-delimited
// JSON-RPC on its standard input and output. This is OFF unless the instance
// turns it on, and tenants can only choose commands from the list the
// instance's administrator wrote. The command runs with the permissions of the
// Mercury process: see the README before turning it on.

const (
	stdioIdle       = 5 * time.Minute
	stdioMaxProcs   = 8
	stdioStderrKeep = 4 << 10
	stdioStartWait  = 30 * time.Second
	stdioMaxArgs    = 32
	stdioMaxEnv     = 32
)

// StdioOptions is the instance's decision about local MCP servers.
type StdioOptions struct {
	Enabled bool
	// Commands are the absolute paths or command names an orbit may pick.
	Commands []string
	// Max caps the processes running at once; 0 means 8.
	Max int
	// Dir holds the working folders of the processes; empty means a folder
	// under the system temp directory.
	Dir string
	// Idle ends a process nobody used for this long; 0 means 5 minutes.
	Idle time.Duration
	// Backoff is the first wait after a process that dies right away; 0 means 1 s.
	Backoff time.Duration
}

var (
	envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	// Variables that make a process load code or change what a command name
	// means. This is a safety net, not a boundary: the allow-list is.
	blockedEnv = regexp.MustCompile(`(?i)^(LD_.*|DYLD_.*|PATH|PATHEXT|NODE_OPTIONS|NODE_PATH|PYTHONPATH|PYTHONSTARTUP|PYTHONHOME|BASH_ENV|ENV|PERL5OPT|PERL5LIB|RUBYOPT|RUBYLIB|JAVA_TOOL_OPTIONS|_JAVA_OPTIONS|JDK_JAVA_OPTIONS|SYSTEMROOT|COMSPEC)$`)
	// What a process inherits from the server: nothing secret.
	inheritEnv = []string{"PATH", "PATHEXT", "SYSTEMROOT", "SystemDrive", "COMSPEC", "TEMP", "TMP", "TMPDIR", "LANG", "LC_ALL", "TZ", "WINDIR"}
)

// StdioInfo tells the console whether local servers are on and what they may run.
type StdioInfo struct {
	Enabled  bool     `json:"enabled"`
	Commands []string `json:"commands"`
}

// StdioInfo returns the instance's local-server settings.
func (s *Service) StdioInfo() StdioInfo {
	if !s.stdio.opt.Enabled {
		return StdioInfo{Commands: []string{}}
	}
	return StdioInfo{Enabled: true, Commands: append([]string{}, s.stdio.opt.Commands...)}
}

func (p *stdioPool) allowed(cmd string) bool {
	if !p.opt.Enabled || cmd == "" {
		return false
	}
	for _, a := range p.opt.Commands {
		if a == cmd {
			return true
		}
	}
	return false
}

// applyStdio checks an mcp-stdio connector's settings against the instance's rules.
func (s *Service) applyStdio(c *Connector, cfg *Config, in Input, prevSecret string) error {
	if !s.stdio.opt.Enabled {
		return validation("kind", "stdio_off", "local MCP servers are turned off on this server")
	}
	cfg.Command = strings.TrimSpace(cfg.Command)
	if !s.stdio.allowed(cfg.Command) {
		return validation("command", "not_allowed", "this command is not on the list the server's administrator allows")
	}
	if len(cfg.Args) > stdioMaxArgs {
		return validation("args", "too_many", "at most 32 arguments")
	}
	args := make([]string, 0, len(cfg.Args))
	for _, a := range cfg.Args {
		if len(a) > 1024 || strings.ContainsRune(a, 0) {
			return validation("args", "invalid", "an argument is too long or contains a NUL character")
		}
		args = append(args, a)
	}
	cfg.Args = args
	env := map[string]string{}
	if in.Env != nil {
		if len(in.Env) > stdioMaxEnv {
			return validation("env", "too_many", "at most 32 environment variables")
		}
		for k, v := range in.Env {
			if !envNameRe.MatchString(k) || blockedEnv.MatchString(k) {
				return validation("env", "invalid_name", "the environment variable name "+short(k, 40)+" is not allowed")
			}
			if len(v) > 8192 || strings.ContainsRune(v, 0) {
				return validation("env", "invalid_value", "a value is too long or contains a NUL character")
			}
			env[k] = v
		}
		c.secret = ""
		if len(env) > 0 {
			b, _ := json.Marshal(env)
			c.secret = string(b)
		}
	} else if prevSecret != "" {
		_ = json.Unmarshal([]byte(prevSecret), &env)
	}
	cfg.EnvNames = make([]string, 0, len(env))
	for k := range env {
		cfg.EnvNames = append(cfg.EnvNames, k)
	}
	sort.Strings(cfg.EnvNames)
	return nil
}

// stdioEnv reads the sealed environment of a connector.
func stdioEnv(c *Connector) map[string]string {
	env := map[string]string{}
	if c.secret != "" {
		_ = json.Unmarshal([]byte(c.secret), &env)
	}
	return env
}

// stdioSecrets lists the environment values, for hiding them in text.
func stdioSecrets(secret string) string {
	env := map[string]string{}
	if json.Unmarshal([]byte(secret), &env) != nil {
		return secret
	}
	vals := make([]string, 0, len(env))
	for _, v := range env {
		vals = append(vals, v)
	}
	return strings.Join(vals, "\x00")
}

// ---- the pool ----

type stdioPool struct {
	opt StdioOptions
	log *slog.Logger

	mu     sync.Mutex
	procs  map[string]*stdioProc
	crash  map[string]*crashState
	closed bool
	stop   chan struct{}
	once   sync.Once
}

type crashState struct {
	count int
	until time.Time
}

func newStdioPool(opt StdioOptions, log *slog.Logger) *stdioPool {
	if opt.Max <= 0 {
		opt.Max = stdioMaxProcs
	}
	if opt.Idle <= 0 {
		opt.Idle = stdioIdle
	}
	if opt.Backoff <= 0 {
		opt.Backoff = time.Second
	}
	if opt.Dir == "" {
		opt.Dir = filepath.Join(os.TempDir(), "mercury-mcp-stdio")
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &stdioPool{opt: opt, log: log, procs: map[string]*stdioProc{}, crash: map[string]*crashState{}, stop: make(chan struct{})}
}

// caller returns the process for a connector, starting it when needed.
func (p *stdioPool) get(c *Connector) (*stdioProc, error) {
	if !p.opt.Enabled {
		return nil, &Failure{Code: "stdio_off", Detail: "local MCP servers are turned off on this server"}
	}
	if !p.allowed(c.Config.Command) {
		return nil, &Failure{Code: "stdio_not_allowed", Detail: "the server's administrator no longer allows this command"}
	}
	env := stdioEnv(c)
	sum := sha256.New()
	enc := json.NewEncoder(sum)
	_ = enc.Encode([]any{c.Config.Command, c.Config.Args, env})
	fp := hex.EncodeToString(sum.Sum(nil))

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, &Failure{Code: "stdio_off", Detail: "Mercury is shutting down"}
	}
	p.once.Do(func() { go p.janitor() })
	if pr := p.procs[c.ID]; pr != nil {
		if pr.fingerprint == fp && !pr.dead() {
			pr.touch()
			return pr, nil
		}
		delete(p.procs, c.ID)
		go pr.kill()
	}
	if cs := p.crash[c.ID]; cs != nil && time.Now().Before(cs.until) {
		return nil, &Failure{Code: "stdio_crashed", Detail: fmt.Sprintf("the local server keeps stopping; trying again in %s",
			time.Until(cs.until).Round(time.Second))}
	}
	if len(p.procs) >= p.opt.Max {
		// Make room by stopping the process that has been idle longest.
		var oldest string
		for id, pr := range p.procs {
			if pr.busy() == 0 && (oldest == "" || pr.used().Before(p.procs[oldest].used())) {
				oldest = id
			}
		}
		if oldest == "" {
			return nil, &Failure{Code: "stdio_busy", Detail: fmt.Sprintf("%d local servers are already running; try again in a moment", p.opt.Max)}
		}
		go p.procs[oldest].kill()
		delete(p.procs, oldest)
	}
	pr, err := p.start(c, env, fp)
	if err != nil {
		return nil, err
	}
	p.procs[c.ID] = pr
	go p.watch(c.ID, pr)
	return pr, nil
}

// watch notes how a process ended: a quick death starts a growing back-off.
func (p *stdioPool) watch(id string, pr *stdioProc) {
	<-pr.done
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.procs[id] == pr {
		delete(p.procs, id)
	}
	if pr.stopped.Load() {
		return // we ended it: idle, replaced or shutting down
	}
	cs := p.crash[id]
	if cs == nil {
		cs = &crashState{}
		p.crash[id] = cs
	}
	if time.Since(pr.started) > 30*time.Second {
		cs.count = 0
	}
	delay := p.opt.Backoff << min(cs.count, 5)
	cs.count++
	cs.until = time.Now().Add(delay)
	p.log.Warn("local MCP server stopped", "connector", id, "after", time.Since(pr.started).Round(time.Millisecond).String())
}

func (p *stdioPool) janitor() {
	every := p.opt.Idle / 4
	if every > 30*time.Second {
		every = 30 * time.Second
	}
	if every < 10*time.Millisecond {
		every = 10 * time.Millisecond
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-t.C:
			p.mu.Lock()
			for id, pr := range p.procs {
				if pr.busy() == 0 && time.Since(pr.used()) > p.opt.Idle {
					delete(p.procs, id)
					go pr.kill()
				}
			}
			p.mu.Unlock()
		}
	}
}

func (p *stdioPool) drop(id string) {
	p.mu.Lock()
	pr := p.procs[id]
	delete(p.procs, id)
	delete(p.crash, id)
	p.mu.Unlock()
	if pr != nil {
		go pr.kill()
	}
}

func (p *stdioPool) closeAll() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	list := p.procs
	p.procs = map[string]*stdioProc{}
	close(p.stop)
	p.mu.Unlock()
	var wg sync.WaitGroup
	for _, pr := range list {
		wg.Add(1)
		go func() { defer wg.Done(); pr.kill() }()
	}
	wg.Wait()
}

// count returns the number of running processes (for tests and metrics).
func (p *stdioPool) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.procs)
}

// ---- one process ----

type stdioProc struct {
	cmd         *exec.Cmd
	stdin       io.WriteCloser
	fingerprint string
	started     time.Time
	done        chan struct{}
	stopped     atomic.Bool
	lastUsed    atomic.Int64
	inflight    atomic.Int64
	ids         atomic.Int64

	wmu sync.Mutex // one writer at a time

	mu      sync.Mutex
	waiters map[string]chan rpcMessage
	err     error
	stderr  *tailBuffer

	initOnce sync.Once
	initErr  error
}

func (pr *stdioProc) touch()          { pr.lastUsed.Store(time.Now().UnixMilli()) }
func (pr *stdioProc) used() time.Time { return time.UnixMilli(pr.lastUsed.Load()) }
func (pr *stdioProc) busy() int64     { return pr.inflight.Load() }
func (pr *stdioProc) dead() bool {
	select {
	case <-pr.done:
		return true
	default:
		return false
	}
}

// tailBuffer keeps the last n bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	n   int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.n {
		t.buf = t.buf[len(t.buf)-t.n:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(strings.ToValidUTF8(string(t.buf), ""))
}

func (p *stdioPool) start(c *Connector, env map[string]string, fp string) (*stdioProc, error) {
	path := c.Config.Command
	if !filepath.IsAbs(path) {
		var err error
		if path, err = exec.LookPath(path); err != nil {
			return nil, &Failure{Code: "stdio_start", Detail: "the command was not found on this server"}
		}
	}
	dir := filepath.Join(p.opt.Dir, safeName(c.ID))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, &Failure{Code: "stdio_start", Detail: "cannot create the working folder"}
	}
	cmd := exec.CommandContext(context.Background(), path, c.Config.Args...) //nolint:gosec // running the connector's configured command is the feature
	cmd.Dir = dir
	cmd.Env = childEnv(env)
	prepare(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// A writer (not a file) makes Wait finish the copy before it returns, so
	// no last line is lost; WaitDelay stops a grandchild that keeps the pipe
	// open from holding Wait forever.
	pipeR, pipeW := io.Pipe()
	cmd.Stdout = pipeW
	cmd.WaitDelay = 2 * time.Second
	tail := &tailBuffer{n: stdioStderrKeep}
	cmd.Stderr = tail
	if err := cmd.Start(); err != nil {
		_ = pipeW.Close()
		_ = pipeR.Close()
		return nil, &Failure{Code: "stdio_start", Detail: scrubText(startReason(err), stdioSecrets(c.secret))}
	}
	attach(cmd)
	pr := &stdioProc{cmd: cmd, stdin: stdin, fingerprint: fp, started: time.Now(), done: make(chan struct{}),
		waiters: map[string]chan rpcMessage{}, stderr: tail}
	pr.touch()
	go pr.read(pipeR)
	go func() {
		err := cmd.Wait()
		_ = pipeW.Close()
		killTree(cmd) // whatever the process left running goes with it
		forget(cmd)
		pr.mu.Lock()
		if pr.err == nil {
			pr.err = err
			if pr.err == nil {
				pr.err = io.EOF
			}
		}
		pr.mu.Unlock()
		close(pr.done)
	}()
	return pr, nil
}

func startReason(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return "the command could not be started: " + pe.Err.Error()
	}
	return "the command could not be started"
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, s)
}

// childEnv builds a process's environment: a few harmless variables of the
// server (never its secrets) plus the connector's own.
func childEnv(own map[string]string) []string {
	var out []string
	for _, name := range inheritEnv {
		if v, ok := os.LookupEnv(name); ok {
			out = append(out, name+"="+v)
		}
	}
	if runtime.GOOS == "windows" {
		// The inherited names are matched case-insensitively there.
		out = dedupeEnv(out)
	}
	keys := make([]string, 0, len(own))
	for k := range own {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, k+"="+own[k])
	}
	return out
}

func dedupeEnv(env []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range env {
		k, _, _ := strings.Cut(e, "=")
		k = strings.ToUpper(k)
		if !seen[k] {
			seen[k] = true
			out = append(out, e)
		}
	}
	return out
}

// read parses the process's standard output, one JSON message per line;
// lines that are not JSON (a server's stray logging) are ignored.
func (pr *stdioProc) read(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxResponse)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var m rpcMessage
		if json.Unmarshal(line, &m) != nil {
			continue
		}
		switch {
		case m.Method != "" && len(m.ID) > 0:
			go pr.answerServer(&m)
		case m.Method != "":
			// A notification (progress, log message): nothing to do.
		default:
			key := strings.TrimSpace(string(m.ID))
			pr.mu.Lock()
			w := pr.waiters[key]
			pr.mu.Unlock()
			if w != nil {
				select {
				case w <- m:
				default:
				}
			}
		}
	}
	if err := sc.Err(); errors.Is(err, bufio.ErrTooLong) {
		pr.mu.Lock()
		pr.err = fmt.Errorf("the local server sent an oversized or unreadable line: %w", err)
		pr.mu.Unlock()
		pr.kill() // it cannot be trusted to stay in step
	}
}

func (pr *stdioProc) answerServer(m *rpcMessage) {
	reply := map[string]any{"jsonrpc": "2.0", "id": m.ID}
	if m.Method == "ping" {
		reply["result"] = map[string]any{}
	} else {
		reply["error"] = map[string]any{"code": -32601, "message": "Mercury does not support " + m.Method}
	}
	_ = pr.write(reply)
}

func (pr *stdioProc) write(msg any) error {
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	pr.wmu.Lock()
	defer pr.wmu.Unlock()
	_, err = pr.stdin.Write(b)
	return err
}

// kill stops the process and everything it started.
func (pr *stdioProc) kill() {
	if !pr.dead() {
		pr.stopped.Store(true) // ended on purpose, not a crash
	}
	_ = pr.stdin.Close()
	select {
	case <-pr.done:
	case <-time.After(300 * time.Millisecond):
	}
	killTree(pr.cmd) // also what the process left running behind
	select {
	case <-pr.done:
	case <-time.After(5 * time.Second):
	}
}

// failure describes why the process cannot answer, with its last words.
func (pr *stdioProc) failure(secret string) *Failure {
	detail := "the local server stopped"
	if t := pr.stderr.String(); t != "" {
		detail += ": " + short(t, 600)
	}
	return &Failure{Code: "stdio_crashed", Detail: scrubText(detail, secret)}
}

// call sends one request and waits for its answer.
func (pr *stdioProc) call(ctx context.Context, method string, params any, secret string) (json.RawMessage, error) {
	pr.inflight.Add(1)
	defer pr.inflight.Add(-1)
	pr.touch()
	id := pr.ids.Add(1)
	key := fmt.Sprint(id)
	w := make(chan rpcMessage, 1)
	pr.mu.Lock()
	pr.waiters[key] = w
	pr.mu.Unlock()
	defer func() {
		pr.mu.Lock()
		delete(pr.waiters, key)
		pr.mu.Unlock()
	}()
	if pr.dead() {
		return nil, pr.failure(secret)
	}
	if err := pr.write(rpc(id, method, params)); err != nil {
		return nil, pr.failure(secret)
	}
	select {
	case m := <-w:
		if m.Error != nil {
			return nil, m.Error
		}
		return m.Result, nil
	case <-pr.done:
		return nil, pr.failure(secret)
	case <-ctx.Done():
		// Tell a well-behaved server to stop working on it.
		_ = pr.write(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": id}})
		return nil, ctx.Err()
	}
}

func (pr *stdioProc) handshake(ctx context.Context, secret string) error {
	pr.initOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stdioStartWait)
		defer cancel()
		_, err := pr.call(ctx, "initialize", map[string]any{
			"protocolVersion": mcpProtocol,
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]string{"name": "Mercury", "version": "0.1"},
		}, secret)
		if err != nil {
			var f *Failure
			if !errors.As(err, &f) {
				err = &Failure{Code: "not_mcp", Detail: "the local server did not answer the MCP handshake: " + scrubText(err.Error(), secret)}
			}
			pr.initErr = err
			return
		}
		pr.initErr = pr.write(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	})
	return pr.initErr
}

// stdioCaller is the rpcCaller of a local server.
type stdioCaller struct {
	pool *stdioPool
	conn *Connector
}

func (sc stdioCaller) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	secret := stdioSecrets(sc.conn.secret)
	pr, err := sc.pool.get(sc.conn)
	if err != nil {
		return nil, err
	}
	if err := pr.handshake(ctx, secret); err != nil {
		// A process that failed its handshake is not kept.
		sc.pool.mu.Lock()
		if sc.pool.procs[sc.conn.ID] == pr {
			delete(sc.pool.procs, sc.conn.ID)
		}
		sc.pool.mu.Unlock()
		go pr.kill()
		return nil, err
	}
	return pr.call(ctx, method, params, secret)
}
