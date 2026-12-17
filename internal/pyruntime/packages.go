package pyruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Package jobs: installing and removing libraries runs pip, one job at a
// time, in the background. Each job keeps the pip output as its log.
const (
	JobQueued  = "queued"
	JobRunning = "running"
	JobDone    = "done"
	JobFailed  = "failed"

	maxJobLog  = 256 << 10
	maxJobs    = 20 // kept in memory
	maxWaiting = 10 // queued at once
	pipTimeout = 20 * time.Minute
)

// Job is one pip job.
type Job struct {
	ID      string     `json:"id"`
	Op      string     `json:"op"`   // install | remove | rebuild
	Spec    string     `json:"spec"` // what it is about; empty for rebuild
	State   string     `json:"state"`
	Error   string     `json:"error,omitempty"`
	Started time.Time  `json:"started_at"`
	Ended   *time.Time `json:"ended_at,omitempty"`
	Log     string     `json:"log,omitempty"`
}

type job struct {
	mu   sync.Mutex
	view Job
	log  []byte
	cut  bool
}

func (j *job) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if room := maxJobLog - len(j.log); room > 0 {
		if len(p) > room {
			p = p[:room]
			j.cut = true
		}
		j.log = append(j.log, p...)
	} else {
		j.cut = true
	}
	return len(p), nil
}

func (j *job) printf(format string, a ...any) { _, _ = fmt.Fprintf(j, format+"\n", a...) }

func (j *job) snapshot(withLog bool) Job {
	j.mu.Lock()
	defer j.mu.Unlock()
	v := j.view
	if withLog {
		v.Log = strings.ToValidUTF8(string(j.log), "\uFFFD")
		if j.cut {
			v.Log += "\n[log cut]"
		}
	}
	return v
}

func (j *job) finish(state, errMsg string) {
	j.mu.Lock()
	now := time.Now().UTC()
	j.view.State, j.view.Error, j.view.Ended = state, errMsg, &now
	j.mu.Unlock()
}

// packages is the library side of a Manager.
type packages struct {
	m *Manager

	pipMu sync.Mutex // one pip at a time

	mu        sync.Mutex
	jobs      []*job
	waiting   int
	seq       int
	installed map[string]string // normalized name -> version, from pip list
}

func newPackages(m *Manager) *packages { return &packages{m: m} }

// PackageInfo is one library for the console.
type PackageInfo struct {
	Name      string    `json:"name"`
	Spec      string    `json:"spec"`
	Installed string    `json:"installed,omitempty"` // version pip reports; empty if not there
	AddedBy   string    `json:"added_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Packages lists the wanted libraries with the version installed.
func (m *Manager) Packages(ctx context.Context) ([]PackageInfo, error) {
	list, err := m.opt.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	inst := m.pkgs.versions(ctx)
	out := make([]PackageInfo, 0, len(list))
	for _, w := range list {
		out = append(out, PackageInfo{Name: w.Name, Spec: w.Spec, Installed: inst[w.Name], AddedBy: w.AddedBy, CreatedAt: w.CreatedAt})
	}
	return out, nil
}

// versions is the cached "pip list"; it is read once and after each job.
func (p *packages) versions(ctx context.Context) map[string]string {
	p.mu.Lock()
	v := p.installed
	p.mu.Unlock()
	if v != nil || !p.m.Ready() {
		return v
	}
	if _, err := os.Stat(p.m.envPython()); err != nil {
		return nil
	}
	return p.refresh(ctx)
}

func (p *packages) refresh(ctx context.Context) map[string]string {
	out, err := p.m.pipOutput(ctx, 2*time.Minute, "list", "--format=json")
	if err != nil {
		return nil
	}
	var rows []struct{ Name, Version string }
	if i := strings.Index(out, "["); i >= 0 {
		out = out[i:]
	}
	if json.Unmarshal([]byte(out), &rows) != nil {
		return nil
	}
	v := map[string]string{}
	for _, r := range rows {
		v[normalizeName(r.Name)] = r.Version
	}
	p.mu.Lock()
	p.installed = v
	p.mu.Unlock()
	return v
}

func (m *Manager) pipArgs(args ...string) []string {
	return append([]string{"-m", "pip", "--disable-pip-version-check", "--no-input"}, args...)
}

// pipOutput runs pip with the environment's Python and returns its output.
func (m *Manager) pipOutput(ctx context.Context, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, m.envPython(), m.pipArgs(args...)...) //nolint:gosec // runs the managed interpreter with arguments Mercury builds itself
	cmd.Env, cmd.Dir = m.helperEnv(), m.dir
	quiet(cmd)
	var out strings.Builder
	cmd.Stdout = &out
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	return out.String(), err
}

// pipJob runs pip for a job, streaming its output into the job's log. The
// index address (it may carry credentials) is never written to the log.
func (m *Manager) pipJob(ctx context.Context, j *job, args ...string) error {
	full := m.pipArgs(args...)
	if m.opt.IndexURL != "" && args[0] == "install" {
		full = append(full, "--index-url", m.opt.IndexURL)
	}
	shown := strings.ReplaceAll(strings.Join(full, " "), m.opt.IndexURL, "<index>")
	if m.opt.IndexURL == "" {
		shown = strings.Join(full, " ")
	}
	j.printf("$ python %s", shown)
	ctx, cancel := context.WithTimeout(ctx, pipTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, m.envPython(), full...) //nolint:gosec // runs the managed interpreter with arguments Mercury builds itself
	cmd.Env, cmd.Dir = m.helperEnv(), m.dir
	quiet(cmd)
	w := &redactWriter{w: j, secret: m.opt.IndexURL}
	cmd.Stdout, cmd.Stderr = w, w
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("pip was stopped: %w", ctx.Err())
		}
		return fmt.Errorf("pip failed: %w", err)
	}
	return nil
}

// redactWriter hides a secret (the index URL) in what passes through.
type redactWriter struct {
	w      *job
	secret string
}

func (r *redactWriter) Write(p []byte) (int, error) {
	if r.secret != "" {
		if s := string(p); strings.Contains(s, r.secret) {
			_, err := r.w.Write([]byte(strings.ReplaceAll(s, r.secret, "<index>")))
			return len(p), err
		}
	}
	return r.w.Write(p)
}

// enqueue registers a job and runs it in the background, after the ones before it.
func (p *packages) enqueue(op, spec string, fn func(ctx context.Context, j *job) error) (Job, error) {
	p.mu.Lock()
	if p.waiting >= maxWaiting {
		p.mu.Unlock()
		return Job{}, ErrTooManyJobs
	}
	p.waiting++
	p.seq++
	j := &job{view: Job{ID: fmt.Sprintf("%d-%d", time.Now().Unix(), p.seq), Op: op, Spec: spec, State: JobQueued, Started: time.Now().UTC()}}
	p.jobs = append(p.jobs, j)
	if len(p.jobs) > maxJobs {
		p.jobs = p.jobs[len(p.jobs)-maxJobs:]
	}
	p.mu.Unlock()
	snap := j.snapshot(false)
	p.m.wg.Add(1)
	go func() {
		defer p.m.wg.Done()
		p.pipMu.Lock()
		defer p.pipMu.Unlock()
		p.mu.Lock()
		p.waiting--
		p.mu.Unlock()
		j.mu.Lock()
		j.view.State = JobRunning
		j.mu.Unlock()
		ctx := p.m.ctx
		err := p.prepare(ctx, j)
		if err == nil {
			err = fn(ctx, j)
		}
		if err != nil {
			j.printf("\n%s", err)
			j.finish(JobFailed, err.Error())
			return
		}
		p.refresh(ctx)
		j.finish(JobDone, "")
	}()
	return snap, nil
}

// prepare makes sure the environment exists (a test runtime has none yet).
func (p *packages) prepare(ctx context.Context, j *job) error {
	if p.m.envValid(p.m.baseNow()) {
		return nil
	}
	j.printf("creating the library environment")
	if _, err := p.m.ensureEnv(ctx); err != nil {
		return err
	}
	p.m.poolReset()
	return nil
}

func (m *Manager) baseNow() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.base
}

func (m *Manager) poolReset() {
	m.mu.Lock()
	pl := m.pool
	m.mu.Unlock()
	if pl != nil {
		pl.Reset()
	}
}

// AddPackage installs a library (or changes its version) in the background
// and, if pip succeeds, puts it in the wanted list.
func (m *Manager) AddPackage(ctx context.Context, spec, actor string) (Job, error) {
	name, clean, err := ParseSpec(spec)
	if err != nil {
		return Job{}, err
	}
	if !m.Ready() {
		return Job{}, ErrNotReady
	}
	return m.pkgs.enqueue("install", clean, func(jctx context.Context, j *job) error {
		if err := m.pipJob(jctx, j, "install", clean); err != nil {
			return err
		}
		return m.opt.Store.Put(m.ctx, Wanted{Name: name, Spec: clean, AddedBy: actor})
	})
}

// RemovePackage uninstalls a library of the wanted list and drops it from the list.
func (m *Manager) RemovePackage(ctx context.Context, name string) (Job, error) {
	key := normalizeName(strings.TrimSpace(name))
	list, err := m.opt.Store.List(ctx)
	if err != nil {
		return Job{}, err
	}
	found := false
	for _, w := range list {
		found = found || w.Name == key
	}
	if !found {
		return Job{}, ErrNotFound
	}
	if !m.Ready() {
		return Job{}, ErrNotReady
	}
	return m.pkgs.enqueue("remove", key, func(jctx context.Context, j *job) error {
		if err := m.pipJob(jctx, j, "uninstall", "--yes", key); err != nil {
			return err
		}
		return m.opt.Store.Delete(m.ctx, key)
	})
}

// RebuildEnv throws the environment away and installs the whole wanted list
// again. It waits for runs in progress to end first.
func (m *Manager) RebuildEnv() (Job, error) {
	if !m.Ready() {
		return Job{}, ErrNotReady
	}
	return m.pkgs.enqueue("rebuild", "", func(jctx context.Context, j *job) error {
		return m.rebuild(jctx, j)
	})
}

func (m *Manager) rebuild(ctx context.Context, j *job) error {
	m.mu.Lock()
	pl := m.pool
	m.mu.Unlock()
	m.set(StateInstalling, 95, "rebuilding the library environment", "")
	defer func() {
		if m.State() == StateInstalling {
			m.set(StateReady, 100, "", "")
		}
	}()
	if pl != nil {
		if err := pl.Drain(60 * time.Second); err != nil {
			return err
		}
	}
	j.printf("removing the old environment")
	if err := os.RemoveAll(m.envDir()); err != nil {
		return err
	}
	if _, err := m.ensureEnv(ctx); err != nil {
		return err
	}
	m.poolReset()
	return m.reinstallWanted(ctx, j)
}

// State returns the current state name.
func (m *Manager) State() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

func (m *Manager) reinstallWanted(ctx context.Context, j *job) error {
	list, err := m.opt.Store.List(ctx)
	if err != nil || len(list) == 0 {
		return err
	}
	args := []string{"install"}
	for _, w := range list {
		args = append(args, w.Spec)
	}
	return m.pipJob(ctx, j, args...)
}

// rebuildAfterEnv installs the wanted list into a freshly made environment.
func (p *packages) rebuildAfterEnv() {
	list, err := p.m.opt.Store.List(p.m.ctx)
	if err != nil || len(list) == 0 {
		return
	}
	if _, err := p.enqueue("rebuild", "", func(ctx context.Context, j *job) error { return p.m.reinstallWanted(ctx, j) }); err != nil {
		p.m.log.Warn("python rebuild not queued", "err", err)
	}
}

// Jobs lists the recent package jobs, newest first, without their logs.
func (m *Manager) Jobs() []Job {
	m.pkgs.mu.Lock()
	defer m.pkgs.mu.Unlock()
	out := make([]Job, 0, len(m.pkgs.jobs))
	for i := len(m.pkgs.jobs) - 1; i >= 0; i-- {
		out = append(out, m.pkgs.jobs[i].snapshot(false))
	}
	return out
}

// JobLog returns one job with its log.
func (m *Manager) JobLog(id string) (Job, bool) {
	m.pkgs.mu.Lock()
	defer m.pkgs.mu.Unlock()
	for _, j := range m.pkgs.jobs {
		if j.view.ID == id {
			return j.snapshot(true), true
		}
	}
	return Job{}, false
}
