package pyruntime

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// States of the runtime.
const (
	StateNotInstalled = "not_installed"
	StateInstalling   = "installing"
	StateReady        = "ready"
	StateFailed       = "failed"
)

// Options configure a Manager.
type Options struct {
	// DataDir is Mercury's data directory; everything lives in <DataDir>/python.
	DataDir string
	Log     *slog.Logger

	// Archive is the path of the pinned build for an offline install
	// (MERCURY_PYTHON_ARCHIVE); its checksum is still verified.
	Archive string
	// IndexURL is the package index pip uses (MERCURY_PYTHON_INDEX_URL).
	IndexURL string

	Warm     int  // spare processes
	MaxRuns  int  // runs at once
	MemoryMB int  // per run; 0 = no limit
	Network  bool // let the code use the network

	Store Store // the wanted package list; a memory one when nil

	// OnChange is called, with no lock held, when the runtime becomes ready or stops being ready.
	OnChange func(ready bool)

	// Disabled turns the managed Python off (a sidecar runs the step): nothing
	// is detected, installed or started.
	Disabled bool

	// For tests.
	Interpreter string       // use this Python as the runtime instead of installing one
	Asset       *Asset       // use this build instead of the pinned one
	DownloadURL string       // download from here instead of GitHub
	HTTPClient  *http.Client // for the download
	QueueWait   time.Duration
	IdleRetire  time.Duration
}

// Status is the runtime's state, for the console.
type Status struct {
	State     string `json:"state"` // not_installed | installing | ready | failed
	Percent   int    `json:"percent"`
	Step      string `json:"step,omitempty"` // what installing is doing now
	Error     string `json:"error,omitempty"`
	Supported bool   `json:"supported"` // there is a build for this platform
	Offline   bool   `json:"offline"`   // an archive is configured: no download
	Python    string `json:"python,omitempty"`
	Release   string `json:"release"`
	Platform  string `json:"platform"`
	Env       bool   `json:"env"`      // the library environment exists
	Packages  int    `json:"packages"` // libraries in the wanted list
}

// Manager owns the Python runtime of this server: install, libraries, the
// process pool. Create it with New; nothing is started until it is needed.
type Manager struct {
	opt   Options
	log   *slog.Logger
	dir   string // <data>/python
	asset Asset
	ok    bool // there is a build for this platform

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu      sync.Mutex
	state   string
	percent int
	step    string
	errMsg  string
	version string
	base    string // the base interpreter, when installed
	pool    *Pool
	prewarm atomic.Bool // set by Install: start the spares when it is done
	pkgs    *packages
}

// New looks at the data directory: an installed runtime is picked up, and
// nothing else happens (no download, no process).
func New(opt Options) (*Manager, error) {
	if opt.Log == nil {
		opt.Log = slog.New(slog.DiscardHandler)
	}
	if opt.Warm < 0 {
		opt.Warm = 0
	}
	if opt.MaxRuns < 1 {
		opt.MaxRuns = max(runtime.NumCPU(), 2)
	}
	if opt.Store == nil {
		opt.Store = NewMemoryStore()
	}
	if opt.DownloadURL == "" {
		opt.DownloadURL = DownloadBase
	}
	if opt.HTTPClient == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.ResponseHeaderTimeout = 30 * time.Second
		opt.HTTPClient = &http.Client{Transport: tr}
	}
	// Python processes run in their own working folders, so every path to the
	// interpreter must be absolute: a relative data folder (-data ./data)
	// would point nowhere from there.
	dataDir, err := filepath.Abs(opt.DataDir)
	if err != nil {
		return nil, fmt.Errorf("python folder: %w", err)
	}
	opt.DataDir = dataDir
	m := &Manager{opt: opt, log: opt.Log, dir: filepath.Join(opt.DataDir, "python"), state: StateNotInstalled}
	if opt.Asset != nil {
		m.asset, m.ok = *opt.Asset, true
	} else {
		m.asset, m.ok = CurrentAsset()
	}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	m.pkgs = newPackages(m)
	switch {
	case opt.Disabled:
	case opt.Interpreter != "":
		m.base, m.version, m.state, m.percent = opt.Interpreter, "system", StateReady, 100
	case m.ok:
		if _, err := os.Stat(m.baseInterpreter()); err == nil {
			m.base, m.version = m.baseInterpreter(), PythonVersion
			m.state, m.percent = StateInstalling, 95
			m.step = "checking the library environment"
			m.goFinish()
		} else {
			m.cleanLeftovers()
		}
		m.cleanStaleRuns(time.Hour) // also when installed: a killed server leaves run folders
	}
	if m.state == StateReady {
		m.becameReady(false)
	}
	return m, nil
}

func (m *Manager) tagDir() string { return filepath.Join(m.dir, Release) }

// baseInterpreter is where the pinned build puts its python.
func (m *Manager) baseInterpreter() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(m.tagDir(), "python", "python.exe")
	}
	return filepath.Join(m.tagDir(), "python", "bin", "python3")
}

func (m *Manager) envDir() string { return filepath.Join(m.dir, "env") }

func (m *Manager) envPython() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(m.envDir(), "Scripts", "python.exe")
	}
	return filepath.Join(m.envDir(), "bin", "python")
}

// interpreter is what runs the code: the environment's python when it exists.
func (m *Manager) interpreter() string {
	if _, err := os.Stat(m.envPython()); err == nil {
		return m.envPython()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.base
}

// cleanLeftovers removes what an install that was cut short left behind.
func (m *Manager) cleanLeftovers() {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") || e.Name() == "download" {
			_ = os.RemoveAll(filepath.Join(m.dir, e.Name()))
		}
	}
}

// cleanStaleRuns removes the folders of runs and spares that a killed server
// (SIGKILL, power loss) could not remove. Other Mercury processes may share
// the data folder, so only folders older than any live run or spare are taken
// (a run lasts under a minute, a spare retires after IdleRetire).
func (m *Manager) cleanStaleRuns(older time.Duration) {
	dir := filepath.Join(m.dir, "tmp")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "run-") {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > older {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

// Ready reports whether Python can run code now.
func (m *Manager) Ready() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state == StateReady
}

// Status reports the runtime.
func (m *Manager) Status() Status {
	m.mu.Lock()
	s := Status{State: m.state, Percent: m.percent, Step: m.step, Error: m.errMsg, Supported: m.ok || m.opt.Interpreter != "",
		Offline: m.opt.Archive != "", Python: m.version, Release: Release, Platform: runtime.GOOS + "/" + runtime.GOARCH}
	m.mu.Unlock()
	if s.State == StateReady || s.State == StateInstalling {
		_, err := os.Stat(m.envPython())
		s.Env = err == nil
	}
	if list, err := m.opt.Store.List(m.ctx); err == nil {
		s.Packages = len(list)
	}
	return s
}

// PoolStats reports the process pool; zero before Python is ready.
func (m *Manager) PoolStats() Stats {
	m.mu.Lock()
	pl := m.pool
	m.mu.Unlock()
	if pl == nil {
		return Stats{WarmWant: m.opt.Warm, MaxRuns: m.opt.MaxRuns, MemoryMB: m.opt.MemoryMB, Network: m.opt.Network}
	}
	return pl.Stats()
}

func (m *Manager) set(state string, percent int, step, errMsg string) {
	m.mu.Lock()
	was := m.state == StateReady
	m.state, m.percent, m.step, m.errMsg = state, percent, step, errMsg
	now := m.state == StateReady
	m.mu.Unlock()
	if now && !was {
		m.becameReady(m.prewarm.Load())
	} else if was && !now {
		m.changed(false)
	}
}

func (m *Manager) setProgress(percent int, step string) {
	m.mu.Lock()
	m.percent, m.step = percent, step
	m.mu.Unlock()
}

func (m *Manager) changed(ready bool) {
	if m.opt.OnChange != nil {
		m.opt.OnChange(ready)
	}
}

// becameReady makes the pool; with warm it also starts the spares at once (a
// server that merely restarted waits for the first run instead).
func (m *Manager) becameReady(warm bool) {
	m.mu.Lock()
	if m.pool == nil {
		m.pool = NewPool(PoolConfig{Interpreter: m.interpreter, TmpDir: filepath.Join(m.dir, "tmp"),
			Warm: m.opt.Warm, MaxRuns: m.opt.MaxRuns, MemoryMB: m.opt.MemoryMB, Network: m.opt.Network,
			QueueWait: m.opt.QueueWait, IdleRetire: m.opt.IdleRetire, Log: m.log})
	}
	pl := m.pool
	m.mu.Unlock()
	pl.Reset() // the interpreter may have changed (the environment was made)
	if warm {
		pl.Warm()
	}
	m.changed(true)
}

// Run runs a Python step. It is the flow's runner.
func (m *Manager) Run(ctx context.Context, code string, inputs map[string]any, timeout time.Duration) (map[string]any, string, error) {
	m.mu.Lock()
	ready, pl := m.state == StateReady, m.pool
	m.mu.Unlock()
	if !ready || pl == nil {
		return nil, "", &Error{CodeUnavailable, "Python is not installed on this server: an operator installs it in the console (Operator, Python)"}
	}
	return pl.Run(ctx, code, inputs, timeout)
}

// Close stops everything: an install in progress, package jobs and every
// Python process.
func (m *Manager) Close() {
	m.cancel()
	m.mu.Lock()
	pl := m.pool
	m.mu.Unlock()
	if pl != nil {
		pl.Close()
	}
	m.wg.Wait()
}

// Install starts the installation in the background. It fails if Python is
// installed or being installed, or if there is no build for this platform.
func (m *Manager) Install() error {
	if m.opt.Disabled {
		return ErrDisabled
	}
	if !m.ok {
		return ErrUnsupported
	}
	m.mu.Lock()
	switch m.state {
	case StateReady:
		m.mu.Unlock()
		return ErrAlreadyReady
	case StateInstalling:
		m.mu.Unlock()
		return ErrInstalling
	}
	m.state, m.percent, m.step, m.errMsg = StateInstalling, 0, "starting", ""
	m.mu.Unlock()
	m.prewarm.Store(true)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		if err := m.install(); err != nil {
			if m.ctx.Err() != nil {
				m.set(StateNotInstalled, 0, "", "")
				return
			}
			m.log.Error("python install failed", "err", err)
			m.set(StateFailed, 0, "", err.Error())
		}
	}()
	return nil
}

// goFinish completes a runtime that is installed: the environment is made
// (or checked) in the background.
func (m *Manager) goFinish() {
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		if err := m.finish(); err != nil {
			if m.ctx.Err() != nil {
				return
			}
			m.log.Error("python environment failed", "err", err)
			m.set(StateFailed, 0, "", err.Error())
		}
	}()
}

// finish makes sure the environment exists, then marks the runtime ready;
// a rebuilt environment gets its wanted libraries back in the background.
func (m *Manager) finish() error {
	m.setProgress(95, "creating the library environment")
	created, err := m.ensureEnv(m.ctx)
	if err != nil {
		return err
	}
	m.set(StateReady, 100, "", "")
	if created {
		m.pkgs.rebuildAfterEnv()
	}
	return nil
}

func (m *Manager) String() string { return fmt.Sprintf("pyruntime(%s)", m.dir) }
