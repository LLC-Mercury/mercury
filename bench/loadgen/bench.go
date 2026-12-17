package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// proc is a Mercury process this tool started.
type proc struct {
	Name string `json:"name"`
	Mode string `json:"mode"`
	Addr string `json:"addr,omitempty"`
	PID  int    `json:"pid"`
	cmd  *exec.Cmd
	log  string
}

type procStat struct {
	Name     string  `json:"name"`
	AvgRSSMB float64 `json:"avg_rss_mb"`
	MaxRSSMB float64 `json:"max_rss_mb"`
	CPUPct   float64 `json:"cpu_pct_of_one_core"`
}

type pgStat struct {
	Commits, Rollbacks, Deadlocks, TupIns, TupUpd, TupDel, BlksRead, BlksHit, TempFiles int64
}

type scenarioResult struct {
	summary
	PerOp   map[string]summary `json:"per_op,omitempty"`
	PerRepl map[string][2]int  `json:"per_replica_ok_err,omitempty"`
	Procs   []procStat         `json:"processes"`
	PG      *pgStat            `json:"pg_delta,omitempty"`
	// Retries and GaveUp: repeated transactions on the API processes (the worker has no /metrics).
	Retries int64 `json:"tx_retries"`
	GaveUp  int64 `json:"tx_gave_up"`
	Conc    int   `json:"concurrency"`
}

type eventResult struct {
	Name     string  `json:"name"`
	Sent     int     `json:"sent"`
	Received int     `json:"received"`
	P50      float64 `json:"p50_ms"`
	P95      float64 `json:"p95_ms"`
	Max      float64 `json:"max_ms"`
	// FromResponse counts from the moment the publisher got its HTTP answer.
	RP50 float64 `json:"p50_from_response_ms"`
	RP95 float64 `json:"p95_from_response_ms"`
}

type killResult struct {
	KilledReplica int                 `json:"killed_replica"`
	KillAtSec     float64             `json:"kill_at_sec"`
	Before, After map[string][2]int   `json:"-"`
	BeforeRPS     float64             `json:"ok_rps_before"`
	AfterRPS      float64             `json:"ok_rps_after"`
	Errors        map[string]int      `json:"error_kinds"`
	Timeline      []map[string][2]int `json:"-"`
	PerSecondOK   []int               `json:"ok_per_second"`
	PerSecondErr  []int               `json:"err_per_second"`
	Detail        map[string]any      `json:"detail"`
}

type report struct {
	Config    string           `json:"config"`
	DB        string           `json:"db"`
	APIs      int              `json:"apis"`
	Workers   int              `json:"workers"`
	Conc      int              `json:"concurrency"`
	Settings  string           `json:"settings,omitempty"`
	Warmup    string           `json:"warmup"`
	Duration  string           `json:"duration"`
	Mock      string           `json:"mock"`
	Fixture   *fixture         `json:"fixture"`
	Idle      []procStat       `json:"idle_after_setup"`
	Scenarios []scenarioResult `json:"scenarios"`
	Events    []eventResult    `json:"events,omitempty"`
	Kill      *killResult      `json:"kill,omitempty"`
	PGTotal   *pgStat          `json:"pg_total,omitempty"`
	Logs      map[string]any   `json:"logs"`
	// Accounting compares what the mock model served with what Mercury recorded
	// as usage (PostgreSQL only).
	Accounting map[string]any `json:"accounting,omitempty"`
}

type bench struct {
	mercury, out, config, dbKind, name string
	apis, workers, conc, keys          int
	warmup, dur                        time.Duration
	portBase                           int
	pgBase, pgCtr, pgDB                string
	doKill, doEvents                   bool
	isolation, tag, only               string
	extraEnv                           []string
	flowConc                           int
	mock                               *mockModel
	mockAddr                           string

	procs   []*proc
	sampler *sampler
	rep     report
}

func benchMain(args []string) {
	fs := flag.NewFlagSet("bench", flag.ExitOnError)
	b := &bench{mock: &mockModel{}}
	b.mock.bind(fs)
	fs.StringVar(&b.mercury, "mercury", "mercury", "path to the Mercury binary")
	fs.StringVar(&b.out, "out", "bench-out", "working folder: data, logs, results")
	fs.StringVar(&b.config, "config", "A", "A sqlite all-in-one | B postgres 1 api + 1 worker | C 2 api + 1 worker | D 3 api + 1 worker (or set -db, -apis, -workers)")
	fs.StringVar(&b.dbKind, "db", "", "sqlite | postgres (default from -config)")
	fs.IntVar(&b.apis, "apis", 0, "API replicas (default from -config)")
	fs.IntVar(&b.workers, "workers", -1, "worker processes (default from -config; 0 with sqlite means one all-in-one process)")
	fs.IntVar(&b.conc, "conc", 64, "concurrent requests per scenario")
	fs.StringVar(&b.isolation, "pg-isolation", "", "MERCURY_DB_ISOLATION for the processes: serializable (default), repeatable, committed")
	fs.StringVar(&b.tag, "tag", "", "suffix for the names of the run (database, folders, result file), e.g. -tag rc")
	fs.StringVar(&b.only, "only", "", "comma-separated scenarios to run (default: chat,search,flow,mixed)")
	fs.Func("env", "extra environment for the Mercury processes, KEY=VALUE (repeatable)", func(v string) error { b.extraEnv = append(b.extraEnv, v); return nil })
	fs.IntVar(&b.flowConc, "flow-conc", 24, "concurrent requests in the flow scenario (a process runs at most 32 flows at once)")
	fs.IntVar(&b.keys, "keys", 64, "service API keys per kind (limits are per key and per process)")
	fs.DurationVar(&b.warmup, "warmup", 5*time.Second, "warm-up before each measured scenario")
	fs.DurationVar(&b.dur, "dur", 30*time.Second, "measured length of each scenario")
	fs.IntVar(&b.portBase, "port", 19861, "first port for Mercury API processes")
	fs.StringVar(&b.mockAddr, "mock-addr", "127.0.0.1:19850", "mock model address")
	fs.StringVar(&b.pgCtr, "pg-container", "mercury-pg-bench", "docker container with PostgreSQL (for creating databases and reading pg_stat_database)")
	pgEnv := fs.String("pg-env", "MERCURY_BENCH_PG", "environment variable with the server address without a database, postgres://user:password@host:port")
	fs.BoolVar(&b.doEvents, "events", true, "measure event latency between replicas")
	fs.BoolVar(&b.doKill, "kill", false, "also kill the last API replica in the middle of a chat run")
	_ = fs.Parse(args)

	switch strings.ToUpper(b.config) {
	case "A":
		b.dbKind, b.apis, b.workers = or(b.dbKind, "sqlite"), orN(b.apis, 1), orW(b.workers, 0)
	case "B":
		b.dbKind, b.apis, b.workers = or(b.dbKind, "postgres"), orN(b.apis, 1), orW(b.workers, 1)
	case "C":
		b.dbKind, b.apis, b.workers = or(b.dbKind, "postgres"), orN(b.apis, 2), orW(b.workers, 1)
	case "D":
		b.dbKind, b.apis, b.workers = or(b.dbKind, "postgres"), orN(b.apis, 3), orW(b.workers, 1)
	default:
		if b.dbKind == "" || b.apis == 0 || b.workers < 0 {
			fatalf("custom -config needs -db, -apis and -workers")
		}
	}
	b.pgBase = os.Getenv(*pgEnv)
	if b.dbKind == "postgres" && b.pgBase == "" {
		fatalf("set %s to postgres://user:password@host:port", *pgEnv)
	}
	b.pgDB = "bench_" + strings.ToLower(b.config) + strings.ReplaceAll(strings.ToLower(b.tag), "-", "_")
	b.name = strings.ToUpper(b.config) + b.tag
	if err := b.run(); err != nil {
		b.stopAll()
		fatalf("%v", err)
	}
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
func orN(a, b int) int {
	if a != 0 {
		return a
	}
	return b
}
func orW(a, b int) int {
	if a >= 0 {
		return a
	}
	return b
}
func fatalf(f string, a ...any) { fmt.Fprintf(os.Stderr, "loadgen: "+f+"\n", a...); os.Exit(1) }
func (b *bench) logf(f string, a ...any) {
	fmt.Fprintf(os.Stderr, "[%s] "+f+"\n", append([]any{time.Now().Format("15:04:05")}, a...)...)
}

// start launches one Mercury process.
func (b *bench) start(name, mode, addr string, dataDir string) (*proc, error) {
	args := []string{"-mode", mode, "-data", dataDir, "-log-level", "info"}
	if addr != "" {
		args = append(args, "-addr", addr)
	}
	cmd := exec.CommandContext(context.Background(), b.mercury, args...) //nolint:gosec // operator-supplied binary and fixed arguments
	env := []string{}
	for _, e := range os.Environ() { // nothing of the caller's MERCURY_* reaches the child
		if !strings.HasPrefix(e, "MERCURY_") {
			env = append(env, e)
		}
	}
	env = append(env, "MERCURY_ALLOW_PRIVATE_EGRESS=true", "MERCURY_LOG_FORMAT=json", "MERCURY_ALLOW_SIGNUP=true")
	if b.dbKind == "postgres" {
		env = append(env, "MERCURY_DB="+b.pgBase+"/"+b.pgDB+"?sslmode=disable", "MERCURY_EVENTS=db", "MERCURY_STORAGE=fs")
		if b.isolation != "" {
			env = append(env, "MERCURY_DB_ISOLATION="+b.isolation)
		}
	}
	env = append(env, b.extraEnv...)
	cmd.Env = env
	logPath := filepath.Join(b.out, "logs", fmt.Sprintf("%s-%s.log", b.name, name))
	lf, err := os.Create(logPath) //nolint:gosec // path comes from the operator's command line
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = lf, lf
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &proc{Name: name, Mode: mode, Addr: addr, PID: cmd.Process.Pid, cmd: cmd, log: logPath}
	b.procs = append(b.procs, p)
	go func() { _ = cmd.Wait(); _ = lf.Close() }()
	return p, nil
}

func waitReady(base string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, base+"/readyz", nil)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				return nil
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("%s not ready after %s", base, timeout)
}

func (b *bench) stopAll() {
	for _, p := range b.procs {
		if p.cmd != nil && p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
	}
}

func (b *bench) psql(query string) (string, error) {
	out, err := exec.CommandContext(context.Background(), "docker", "exec", b.pgCtr, "psql", "-U", "postgres", "-d", b.pgDB, "-At", "-F", ",", "-c", query).CombinedOutput() //nolint:gosec // operator-supplied binary and fixed arguments
	return strings.TrimSpace(string(out)), err
}

func (b *bench) pgSnapshot() *pgStat {
	if b.dbKind != "postgres" {
		return nil
	}
	out, err := b.psql(`SELECT xact_commit, xact_rollback, deadlocks, tup_inserted, tup_updated, tup_deleted, blks_read, blks_hit, temp_files FROM pg_stat_database WHERE datname = current_database()`)
	if err != nil {
		b.logf("pg stats: %v", err)
		return nil
	}
	f := strings.Split(out, ",")
	if len(f) < 9 {
		return nil
	}
	n := func(i int) int64 { v, _ := strconv.ParseInt(f[i], 10, 64); return v }
	return &pgStat{n(0), n(1), n(2), n(3), n(4), n(5), n(6), n(7), n(8)}
}

func (a *pgStat) minus(o *pgStat) *pgStat {
	if a == nil || o == nil {
		return nil
	}
	return &pgStat{a.Commits - o.Commits, a.Rollbacks - o.Rollbacks, a.Deadlocks - o.Deadlocks, a.TupIns - o.TupIns, a.TupUpd - o.TupUpd,
		a.TupDel - o.TupDel, a.BlksRead - o.BlksRead, a.BlksHit - o.BlksHit, a.TempFiles - o.TempFiles}
}

func (b *bench) run() error {
	dataDir := filepath.Join(b.out, "data-"+b.name)
	_ = os.RemoveAll(dataDir)
	for _, d := range []string{dataDir, filepath.Join(b.out, "logs")} {
		//nolint:gosec // bench scratch directory
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	absData, _ := filepath.Abs(dataDir)
	intr := make(chan os.Signal, 1)
	signal.Notify(intr, os.Interrupt)
	go func() { <-intr; b.stopAll(); os.Exit(130) }()
	defer b.stopAll()

	srv, err := b.mock.serve(b.mockAddr)
	if err != nil {
		return fmt.Errorf("mock: %w", err)
	}
	defer func() { _ = srv.Close() }()
	mockURL := "http://" + b.mockAddr + "/v1"

	if b.dbKind == "postgres" {
		out, err := exec.CommandContext(context.Background(), "docker", "exec", b.pgCtr, "psql", "-U", "postgres", "-c", "DROP DATABASE IF EXISTS "+b.pgDB+" WITH (FORCE)", "-c", "CREATE DATABASE "+b.pgDB).CombinedOutput() //nolint:gosec // operator-supplied binary and fixed arguments
		if err != nil {
			return fmt.Errorf("create database: %w: %s", err, out)
		}
	}

	// The first process creates master.key and migrates; the others start after it.
	var bases []string
	var apiProcs []*proc
	mode := "api"
	if b.dbKind == "sqlite" && b.workers == 0 {
		mode = "all"
	}
	for i := 0; i < b.apis; i++ {
		addr := fmt.Sprintf("127.0.0.1:%d", b.portBase+i)
		p, err := b.start(fmt.Sprintf("api%d", i+1), mode, addr, absData)
		if err != nil {
			return err
		}
		if err := waitReady("http://"+addr, 60*time.Second); err != nil {
			return err
		}
		bases = append(bases, "http://"+addr)
		apiProcs = append(apiProcs, p)
	}
	for i := 0; i < b.workers; i++ {
		if _, err := b.start(fmt.Sprintf("worker%d", i+1), "worker", "", absData); err != nil {
			return err
		}
	}
	time.Sleep(2 * time.Second)

	b.sampler = newSampler(b.procs)
	b.sampler.start()
	defer b.sampler.stop()

	fx, err := setup(bases[0], mockURL, b.keys, b.logf)
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	b.rep = report{Config: b.name, DB: b.dbKind, Settings: strings.TrimSpace("MERCURY_DB_ISOLATION=" + or(b.isolation, "serializable(default)") + " " + strings.Join(b.extraEnv, " ")), APIs: b.apis, Workers: b.workers, Conc: b.conc,
		Warmup: b.warmup.String(), Duration: b.dur.String(), Fixture: fx,
		Mock: fmt.Sprintf("ttft %s, %.0f tok/s, %d tokens, embeddings %s, %d dims", b.mock.TTFT, b.mock.TPS, b.mock.Tokens, b.mock.Embed, b.mock.Dims),
		Logs: map[string]any{}}
	b.prewarm(bases, fx)
	time.Sleep(3 * time.Second)
	b.rep.Idle = b.sampler.window(time.Now().Add(-3*time.Second), time.Now())
	b.logf("idle RSS: %s", fmtProcs(b.rep.Idle))

	t := newTarget(bases, fx, false)
	for _, sc := range []struct {
		name string
		fn   op
		conc int
	}{{"chat", chatOp, b.conc}, {"search", searchOp, b.conc}, {"flow", flowOp, b.flowConc}, {"mixed", mixedOp, b.conc}} {
		if b.only != "" && !strings.Contains(","+b.only+",", ","+sc.name+",") {
			continue
		}
		b.rep.Scenarios = append(b.rep.Scenarios, b.scenario(t, sc.name, sc.fn, sc.conc))
		time.Sleep(3 * time.Second)
	}

	if b.doEvents {
		if b.apis >= 2 {
			b.rep.Events = append(b.rep.Events, b.eventTest(fx, bases[0], bases[1], "replica 1 -> replica 2, idle", nil))
			b.rep.Events = append(b.rep.Events, b.eventTest(fx, bases[0], bases[1], "replica 1 -> replica 2, under chat load", t))
		}
		b.rep.Events = append(b.rep.Events, b.eventTest(fx, bases[0], bases[0], "same replica (control), idle", nil))
	}
	if b.doKill && b.apis >= 2 {
		b.rep.Kill = b.killTest(fx, bases, apiProcs)
	}
	b.rep.PGTotal = b.pgSnapshot()
	b.rep.Accounting = b.accounting()
	b.scanLogs()

	js, _ := json.MarshalIndent(b.rep, "", "  ")
	_ = os.WriteFile(filepath.Join(b.out, "result-"+b.name+".json"), js, 0o644) //nolint:gosec // benchmark results are meant to be read by others
	b.print()
	return nil
}

func (b *bench) scenario(t *target, name string, fn op, conc int) scenarioResult {
	b.logf("scenario %s: %d clients, warm-up %s, measured %s", name, conc, b.warmup, b.dur)
	t0 := time.Now()
	before := b.pgSnapshot()
	r0, g0 := b.scrapeRetries(t.bases)
	var mStart time.Time
	samples := runLoad(t, fn, conc, b.warmup, b.dur, func(el time.Duration) {
		if mStart.IsZero() && el >= b.warmup {
			mStart = time.Now()
		}
	})
	if mStart.IsZero() {
		mStart = t0.Add(b.warmup)
	}
	mEnd := t0.Add(b.warmup + b.dur)
	res := scenarioResult{summary: summarize(name, samples, b.dur), Conc: conc}
	res.Procs = b.sampler.window(mStart, mEnd)
	res.PG = b.pgSnapshot().minus(before)
	r1, g1 := b.scrapeRetries(t.bases)
	res.Retries, res.GaveUp = r1-r0, g1-g0
	if name == "mixed" {
		res.PerOp = map[string]summary{}
		by := map[string][]sample{}
		for _, s := range samples {
			by[s.op] = append(by[s.op], s)
		}
		for op, ss := range by {
			res.PerOp[op] = summarize(op, ss, b.dur)
		}
	}
	res.PerRepl = map[string][2]int{}
	for _, s := range samples {
		k := fmt.Sprintf("api%d", s.replica+1)
		v := res.PerRepl[k]
		if s.ok {
			v[0]++
		} else {
			v[1]++
		}
		res.PerRepl[k] = v
	}
	b.logf("  %s: %.1f req/s p50 %.0f p95 %.0f p99 %.0f ms, errors %d/%d %v", name, res.RPS, res.P50, res.P95, res.P99, res.Errors, res.Requests, res.ErrKinds)
	return res
}

// eventTest subscribes to the orbit's event stream on subBase, makes events on
// pubBase (an assistant is created and deleted) and measures how long each
// creation takes to arrive.
func (b *bench) eventTest(fx *fixture, pubBase, subBase, name string, load *target) eventResult {
	b.logf("events: %s", name)
	const n = 100
	c := &client{hc: newHTTPClient(), token: fx.Token}
	o := "/api/v1/orbits/" + fx.OrbitID
	var mu sync.Mutex
	recv := map[string]time.Time{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", subBase+o+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+fx.Token)
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		b.logf("  subscribe: %v", err)
		return eventResult{Name: name}
	}
	defer func() { _ = resp.Body.Close() }()
	go func() {
		sc := bufio.NewScanner(resp.Body)
		ev := ""
		for sc.Scan() {
			l := sc.Text()
			if strings.HasPrefix(l, "event: ") {
				ev = l[7:]
			} else if strings.HasPrefix(l, "data: ") && ev == "assistant.created" {
				var d struct{ ID string }
				if json.Unmarshal([]byte(l[6:]), &d) == nil && d.ID != "" {
					mu.Lock()
					recv[d.ID] = time.Now()
					mu.Unlock()
				}
			}
		}
	}()
	time.Sleep(500 * time.Millisecond)
	var wg sync.WaitGroup
	if load != nil {
		wg.Add(1)
		go func() { defer wg.Done(); runLoad(load, chatOp, 16, 0, time.Duration(n)*220*time.Millisecond, nil) }()
	}
	sent, got := map[string]time.Time{}, map[string]time.Time{}
	var ids []string
	for i := 0; i < n; i++ {
		t0 := time.Now()
		var a map[string]any
		if err := c.call("POST", pubBase+o+"/assistants", map[string]string{"name": fmt.Sprint("event-", i)}, &a); err != nil {
			b.logf("  publish: %v", err)
			continue
		}
		id := str(a, "id")
		sent[id], got[id] = t0, time.Now()
		ids = append(ids, id)
		time.Sleep(200 * time.Millisecond)
	}
	wg.Wait()
	time.Sleep(1500 * time.Millisecond)
	var d1, d2 []time.Duration
	mu.Lock()
	for _, id := range ids {
		if r, ok := recv[id]; ok {
			d1 = append(d1, r.Sub(sent[id]))
			d2 = append(d2, max(r.Sub(got[id]), 0))
		}
	}
	mu.Unlock()
	for _, id := range ids {
		_ = c.call("DELETE", pubBase+o+"/assistants/"+id, nil, nil)
	}
	sortD(d1)
	sortD(d2)
	res := eventResult{Name: name, Sent: len(ids), Received: len(d1), P50: ms(pct(d1, .5)), P95: ms(pct(d1, .95)),
		RP50: ms(pct(d2, .5)), RP95: ms(pct(d2, .95))}
	if len(d1) > 0 {
		res.Max = ms(d1[len(d1)-1])
	}
	b.logf("  %s: received %d/%d, p50 %.1f ms p95 %.1f ms (from request), p50 %.1f p95 %.1f (from response)", name, res.Received, res.Sent, res.P50, res.P95, res.RP50, res.RP95)
	return res
}

func sortD(d []time.Duration) { sort.Slice(d, func(i, j int) bool { return d[i] < d[j] }) }

// killTest runs chat load against all replicas with a balancer-like client that
// skips a replica after a refused connection, and kills the last API process
// partway through.
func (b *bench) killTest(fx *fixture, bases []string, apis []*proc) *killResult {
	victim := len(apis) - 1
	killAt := 12 * time.Second
	total := 30 * time.Second
	b.logf("kill test: api%d is killed %s into a %s chat run", victim+1, killAt, total)
	t := newTarget(bases, fx, true)
	var once sync.Once
	var killedAt time.Duration
	samples := runLoad(t, chatOp, b.conc, 0, total, func(el time.Duration) {
		if el >= killAt {
			once.Do(func() {
				_ = apis[victim].cmd.Process.Kill()
				killedAt = el
			})
		}
	})
	k := &killResult{KilledReplica: victim + 1, KillAtSec: killAt.Seconds(), Errors: map[string]int{}}
	secs := int(total.Seconds())
	k.PerSecondOK, k.PerSecondErr = make([]int, secs), make([]int, secs)
	before, after := map[string][2]int{}, map[string][2]int{}
	var okB, okA int
	for _, s := range samples {
		sec := int((s.at).Seconds())
		if sec >= secs {
			sec = secs - 1
		}
		if s.ok {
			k.PerSecondOK[sec]++
		} else {
			k.PerSecondErr[sec]++
			k.Errors[s.err]++
		}
		m := before
		if s.at >= killedAt {
			m = after
		}
		key := fmt.Sprintf("api%d", s.replica+1)
		v := m[key]
		if s.ok {
			v[0]++
			if s.at >= killedAt {
				okA++
			} else {
				okB++
			}
		} else {
			v[1]++
		}
		m[key] = v
	}
	k.BeforeRPS = float64(okB) / killedAt.Seconds()
	k.AfterRPS = float64(okA) / (total - killedAt).Seconds()
	k.Detail = map[string]any{"before_kill_per_replica_ok_err": before, "after_kill_per_replica_ok_err": after, "killed_at_sec": killedAt.Seconds()}
	b.logf("  ok/s before %.1f, after %.1f; errors %v", k.BeforeRPS, k.AfterRPS, k.Errors)
	return k
}

// scanLogs counts warnings and errors in the process logs by message.
func (b *bench) scanLogs() {
	for _, p := range b.procs {
		f, err := os.Open(p.log)
		if err != nil {
			continue
		}
		counts := map[string]int{}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		lines := 0
		for sc.Scan() {
			lines++
			var l map[string]any
			if json.Unmarshal(sc.Bytes(), &l) != nil {
				if s := sc.Text(); strings.Contains(strings.ToLower(s), "panic") {
					counts["non-JSON: "+trunc(s, 80)]++
				}
				continue
			}
			lv, _ := l["level"].(string)
			if lv == "WARN" || lv == "ERROR" {
				msg, _ := l["msg"].(string)
				if e, ok := l["err"].(string); ok {
					msg += ": " + e
				} else if e, ok := l["error"].(string); ok {
					msg += ": " + e
				}
				counts[lv+" "+trunc(msg, 110)]++
			}
		}
		_ = f.Close()
		b.rep.Logs[p.Name] = map[string]any{"lines": lines, "warn_error": counts}
	}
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func fmtProcs(ps []procStat) string {
	var s []string
	for _, p := range ps {
		s = append(s, fmt.Sprintf("%s %.0f MB", p.Name, p.MaxRSSMB))
	}
	return strings.Join(s, ", ")
}

// print writes the results as Markdown on stdout.
func (b *bench) print() {
	r := b.rep
	fmt.Printf("\n### Configuration %s: %s, %d API + %d worker (%d clients, %s after %s warm-up)\n\n", r.Config, r.DB, r.APIs, r.Workers, r.Conc, r.Duration, r.Warmup)
	fmt.Printf("Settings: %s\n\n", r.Settings)
	fmt.Println("| Scenario | req/s | p50, ms | p95, ms | p99, ms | errors | TTFT p50, ms |")
	fmt.Println("|---|---:|---:|---:|---:|---:|---:|")
	for _, s := range r.Scenarios {
		tt := "-"
		if s.TTFTP50 > 0 {
			tt = fmt.Sprintf("%.0f", s.TTFTP50)
		}
		fmt.Printf("| %s | %.1f | %.0f | %.0f | %.0f | %d of %d (%.2f%%) | %s |\n", s.Name, s.RPS, s.P50, s.P95, s.P99, s.Errors, s.Requests, s.ErrRate*100, tt)
		for k, n := range s.ErrKinds {
			fmt.Printf("|  - error: %s | %d |||||\n", k, n)
		}
	}
	for _, s := range r.Scenarios {
		if s.Name == "mixed" {
			fmt.Println("\nMixed, by request kind:")
			fmt.Println("\n| Kind | req/s | p50, ms | p95, ms | p99, ms | errors |")
			fmt.Println("|---|---:|---:|---:|---:|---:|")
			for _, k := range []string{"chat", "search", "flow"} {
				o := s.PerOp[k]
				fmt.Printf("| %s | %.1f | %.0f | %.0f | %.0f | %d of %d |\n", k, o.RPS, o.P50, o.P95, o.P99, o.Errors, o.Requests)
			}
		}
	}
	fmt.Println("\nProcesses (RSS: idle after setup / peak per scenario, MB; CPU: percent of one core, averaged over the measured part):")
	fmt.Println()
	head, sep := "| Process | idle |", "|---|---:|"
	for _, s := range r.Scenarios {
		head += " " + s.Name + " |"
		sep += "---:|"
	}
	fmt.Println(head)
	fmt.Println(sep)
	names := []string{}
	for _, p := range r.Idle {
		names = append(names, p.Name)
	}
	for _, n := range names {
		row := "| " + n + " |"
		for _, p := range r.Idle {
			if p.Name == n {
				row += fmt.Sprintf(" %.0f |", p.MaxRSSMB)
			}
		}
		for _, s := range r.Scenarios {
			for _, p := range s.Procs {
				if p.Name == n {
					row += fmt.Sprintf(" %.0f / %.0f%% |", p.MaxRSSMB, p.CPUPct)
				}
			}
		}
		fmt.Println(row)
	}
	if r.Scenarios[0].PG != nil {
		fmt.Println("\nPostgreSQL, change of pg_stat_database during the measured scenario (warm-up included):")
		fmt.Println("\n| Scenario | commits | rollbacks | deadlocks | transaction repeats (API) | gave up | rows inserted | updated | blocks read from disk |")
		fmt.Println("|---|---:|---:|---:|---:|---:|---:|---:|---:|")
		for _, s := range r.Scenarios {
			if g := s.PG; g != nil {
				fmt.Printf("| %s | %d | %d | %d | %d | %d | %d | %d | %d |\n", s.Name, g.Commits, g.Rollbacks, g.Deadlocks, s.Retries, s.GaveUp, g.TupIns, g.TupUpd, g.BlksRead)
			}
		}
	}
	if len(r.Events) > 0 {
		fmt.Println("\nEvent delay:")
		fmt.Println("\n| Case | received | p50, ms | p95, ms | max, ms | p50 from response, ms | p95 from response, ms |")
		fmt.Println("|---|---:|---:|---:|---:|---:|---:|")
		for _, e := range r.Events {
			fmt.Printf("| %s | %d of %d | %.1f | %.1f | %.1f | %.1f | %.1f |\n", e.Name, e.Received, e.Sent, e.P50, e.P95, e.Max, e.RP50, e.RP95)
		}
	}
	if k := r.Kill; k != nil {
		fmt.Printf("\nKilling api%d at %.0f s: ok/s before %.1f, after %.1f; errors %v\n", k.KilledReplica, k.KillAtSec, k.BeforeRPS, k.AfterRPS, k.Errors)
		fmt.Printf("per replica %v\n", k.Detail)
		fmt.Printf("ok per second: %v\nerrors per second: %v\n", k.PerSecondOK, k.PerSecondErr)
	}
	if r.Accounting != nil {
		fmt.Printf("\nAccounting: %v\n", r.Accounting)
	}
	fmt.Println("\nLogs (warnings and errors by message):")
	for n, v := range r.Logs {
		m := v.(map[string]any)["warn_error"].(map[string]int)
		fmt.Printf("- %s: %d lines, %v\n", n, v.(map[string]any)["lines"], m)
	}
}

// scrapeRetries adds up the transaction-retry counters of the API processes.
func (b *bench) scrapeRetries(bases []string) (retries, gaveUp int64) {
	for _, base := range bases {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, base+"/metrics", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			f := strings.Fields(sc.Text())
			if len(f) == 2 {
				v, _ := strconv.ParseFloat(f[1], 64)
				switch f[0] {
				case "mercury_db_tx_retries_total":
					retries += int64(v)
				case "mercury_db_tx_gave_up_total":
					gaveUp += int64(v)
				}
			}
		}
		_ = resp.Body.Close()
	}
	return
}

// accounting compares the calls the mock model served with the usage Mercury
// recorded: a transaction that ran out of retries loses its usage row.
func (b *bench) accounting() map[string]any {
	if b.dbKind != "postgres" {
		return nil
	}
	out := map[string]any{"mock_chat_calls": b.mock.chat.Load(), "mock_embedding_calls": b.mock.embed.Load()}
	if v, err := b.psql(`SELECT source || '=' || SUM(messages) FROM orbit_usage GROUP BY source ORDER BY 1`); err == nil {
		out["orbit_usage_messages_by_source"] = strings.ReplaceAll(v, "\n", ", ")
	}
	if v, err := b.psql(`SELECT status || '=' || COUNT(*) FROM messages GROUP BY status ORDER BY 1`); err == nil {
		out["saved_assistant_messages_by_status"] = strings.ReplaceAll(v, "\n", ", ")
	}
	if v, err := b.psql(`SELECT COUNT(*) FROM flow_runs`); err == nil {
		out["saved_flow_runs"] = v
	}
	return out
}

// prewarm sends one cheap request with every service key to every API process.
// A process limits keys it has never seen per client address (120 a minute,
// burst 60), so 128 new keys from one address would be refused in the first
// seconds of a scenario; once seen, a key is limited by its own bucket.
func (b *bench) prewarm(bases []string, fx *fixture) {
	b.logf("prewarming %d keys on %d processes", len(fx.ChatKeys)+len(fx.FlowKeys), len(bases))
	hc := newHTTPClient()
	var wg sync.WaitGroup
	for _, base := range bases {
		wg.Add(1)
		go func() {
			defer wg.Done()
			do := func(method, path, key string) {
				for try := 0; try < 200; try++ {
					req, _ := http.NewRequestWithContext(context.Background(), method, base+path, nil)
					req.Header.Set("Authorization", "Bearer "+key)
					resp, err := hc.Do(req)
					if err != nil {
						return
					}
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					if resp.StatusCode != 429 {
						return
					}
					time.Sleep(300 * time.Millisecond)
				}
			}
			for _, k := range fx.ChatKeys {
				do("GET", "/api/v1/service/app", k)
			}
			if b.only == "" || strings.Contains(b.only, "flow") || strings.Contains(b.only, "mixed") {
				for _, k := range fx.FlowKeys {
					do("POST", "/api/v1/service/flows/runs/none/stop", k)
				}
			}
		}()
	}
	wg.Wait()
}
