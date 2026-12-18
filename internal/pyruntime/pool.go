package pyruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// Limits of a run's time, as in the step.
const (
	DefaultTimeout = 5 * time.Second
	MinTimeout     = 100 * time.Millisecond
	MaxTimeout     = 30 * time.Second
)

// PoolConfig is the pool's settings.
type PoolConfig struct {
	// Interpreter is asked for every process: it changes when the
	// environment is created.
	Interpreter func() string
	TmpDir      string
	Warm        int // spare processes kept started
	MaxRuns     int // runs at once
	MemoryMB    int // per process; 0 = no limit
	Network     bool
	// QueueWait is how long a run waits for a free slot before the busy error.
	QueueWait time.Duration
	// StartTimeout is how long a process may take to say it is ready.
	StartTimeout time.Duration
	// IdleRetire: with no run for this long the spares are stopped; the next
	// run starts them again.
	IdleRetire time.Duration
	Log        *slog.Logger
}

// Stats is what the pool reports about itself.
type Stats struct {
	Warm      int   `json:"warm"`        // spare processes ready now
	WarmWant  int   `json:"warm_want"`   // how many it tries to keep
	Starting  int   `json:"starting"`    // spares being started
	Running   int   `json:"running"`     // runs in progress
	Queued    int   `json:"queued"`      // runs waiting for a slot
	MaxRuns   int   `json:"max_runs"`    //
	MemoryMB  int   `json:"memory_mb"`   //
	Network   bool  `json:"network"`     //
	Runs      int64 `json:"runs"`        // runs started since Mercury started
	Failed    int64 `json:"failed"`      // ended with an error
	TimedOut  int64 `json:"timed_out"`   // killed on timeout
	Busy      int64 `json:"busy"`        // refused because all slots were taken
	Started   int64 `json:"started"`     // processes started
	LastRunMS int64 `json:"last_run_ms"` // duration of the last run
}

// Pool keeps spare Python processes and runs one job in each. A process
// never runs a second job, so nothing is shared between runs.
type Pool struct {
	cfg PoolConfig

	mu         sync.Mutex
	spares     []*proc
	starting   int
	active     map[*proc]struct{}
	closed     bool
	janitorRun bool
	cold       bool // spares were retired for idleness; the next run starts them
	lastUse    time.Time
	failTill   time.Time
	slots      chan struct{}
	stop       chan struct{}
	wg         sync.WaitGroup

	queued                                atomic.Int32
	runs, failed, timedOut, busy, started atomic.Int64
	lastRunMS                             atomic.Int64
}

// NewPool makes a pool; it starts nothing until Warm or Run.
func NewPool(cfg PoolConfig) *Pool {
	if cfg.MaxRuns < 1 {
		cfg.MaxRuns = 2
	}
	if cfg.Warm < 0 {
		cfg.Warm = 0
	}
	if cfg.QueueWait <= 0 {
		cfg.QueueWait = 2 * time.Second
	}
	if cfg.StartTimeout <= 0 {
		cfg.StartTimeout = 30 * time.Second
	}
	if cfg.IdleRetire <= 0 {
		cfg.IdleRetire = 10 * time.Minute
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	pl := &Pool{cfg: cfg, active: map[*proc]struct{}{}, slots: make(chan struct{}, cfg.MaxRuns), stop: make(chan struct{}), cold: true}
	return pl
}

func (pl *Pool) procConfig() procConfig {
	return procConfig{Interpreter: pl.cfg.Interpreter(), TmpDir: pl.cfg.TmpDir, MemoryMB: pl.cfg.MemoryMB, Network: pl.cfg.Network}
}

// Stats reports the pool.
func (pl *Pool) Stats() Stats {
	pl.mu.Lock()
	warm := 0
	for _, p := range pl.spares {
		if p.alive() {
			warm++
		}
	}
	starting := pl.starting
	pl.mu.Unlock()
	return Stats{Warm: warm, WarmWant: pl.cfg.Warm, Starting: starting, Running: len(pl.slots), Queued: int(pl.queued.Load()),
		MaxRuns: pl.cfg.MaxRuns, MemoryMB: pl.cfg.MemoryMB, Network: pl.cfg.Network,
		Runs: pl.runs.Load(), Failed: pl.failed.Load(), TimedOut: pl.timedOut.Load(), Busy: pl.busy.Load(),
		Started: pl.started.Load(), LastRunMS: pl.lastRunMS.Load()}
}

// Warm starts the spares (and the janitor that retires them when idle).
func (pl *Pool) Warm() {
	pl.mu.Lock()
	pl.cold = false
	pl.lastUse = time.Now()
	pl.startJanitorLocked()
	pl.mu.Unlock()
	pl.refill()
}

func (pl *Pool) startJanitorLocked() {
	if pl.closed || pl.janitorRun {
		return
	}
	pl.janitorRun = true
	pl.wg.Add(1)
	go pl.janitor()
}

func (pl *Pool) janitor() {
	defer pl.wg.Done()
	every := pl.cfg.IdleRetire / 4
	if every > time.Minute {
		every = time.Minute
	}
	if every < 10*time.Millisecond {
		every = 10 * time.Millisecond
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-pl.stop:
			return
		case <-t.C:
			pl.mu.Lock()
			if !pl.cold && len(pl.slots) == 0 && pl.starting == 0 && time.Since(pl.lastUse) > pl.cfg.IdleRetire {
				pl.cold = true
				for _, p := range pl.spares {
					p.discard()
				}
				pl.spares = nil
			}
			pl.mu.Unlock()
		}
	}
}

// refill starts spares up to the wanted number, in the background.
func (pl *Pool) refill() {
	pl.mu.Lock()
	if pl.closed || pl.cold || time.Now().Before(pl.failTill) {
		pl.mu.Unlock()
		return
	}
	live := pl.spares[:0]
	for _, p := range pl.spares {
		if p.alive() {
			live = append(live, p)
		}
	}
	pl.spares = live
	need := pl.cfg.Warm - len(pl.spares) - pl.starting
	if need > 0 {
		pl.starting += need
		pl.wg.Add(need)
	}
	pl.mu.Unlock()
	for i := 0; i < need; i++ {
		go func() {
			defer pl.wg.Done()
			p, err := pl.startReady()
			pl.mu.Lock()
			pl.starting--
			if err != nil {
				pl.failTill = time.Now().Add(10 * time.Second)
				pl.mu.Unlock()
				pl.cfg.Log.Warn("python spare did not start", "err", err)
				return
			}
			if pl.closed || pl.cold {
				pl.mu.Unlock()
				p.discard()
				return
			}
			p.idleAt = time.Now()
			if len(pl.spares) == 0 {
				pl.lastUse = p.idleAt
			}
			pl.spares = append(pl.spares, p)
			pl.mu.Unlock()
		}()
	}
}

// startReady starts a process and waits for its ready line.
func (pl *Pool) startReady() (*proc, error) {
	p, err := startProc(pl.procConfig())
	if err != nil {
		return nil, err
	}
	pl.started.Add(1)
	if err := p.waitReady(pl.cfg.StartTimeout); err != nil {
		p.discard()
		return nil, err
	}
	return p, nil
}

// take returns a ready process: a spare, or a new one.
func (pl *Pool) take() (*proc, error) {
	pl.mu.Lock()
	for len(pl.spares) > 0 {
		p := pl.spares[0]
		pl.spares = pl.spares[1:]
		if p.alive() {
			pl.mu.Unlock()
			return p, nil
		}
		p.discard()
	}
	pl.mu.Unlock()
	return pl.startReady()
}

// Run runs code (which defines main(inputs)) in a process of its own. A
// timeout of 0 means DefaultTimeout; one over MaxTimeout is cut to it.
func (pl *Pool) Run(ctx context.Context, code string, inputs map[string]any, timeout time.Duration) (map[string]any, string, error) {
	switch {
	case timeout <= 0:
		timeout = DefaultTimeout
	case timeout < MinTimeout:
		timeout = MinTimeout
	case timeout > MaxTimeout:
		timeout = MaxTimeout
	}
	if inputs == nil {
		inputs = map[string]any{}
	}
	in, err := json.Marshal(inputs)
	if err != nil {
		return nil, "", &Error{CodeError, "the inputs cannot be sent to Python: " + err.Error()}
	}
	if len(code)+len(in) > maxJob {
		return nil, "", &Error{CodeError, "the code and inputs are too big for Python (over 8 MB)"}
	}
	if err := pl.acquire(ctx); err != nil {
		return nil, "", err
	}
	defer func() { <-pl.slots }()
	pl.mu.Lock()
	if pl.closed {
		pl.mu.Unlock()
		return nil, "", &Error{CodeUnavailable, "Python is shutting down"}
	}
	pl.cold = false
	pl.lastUse = time.Now()
	pl.startJanitorLocked()
	pl.mu.Unlock()
	pl.runs.Add(1)

	p, err := pl.take()
	pl.refill()
	if err != nil {
		pl.failed.Add(1)
		return nil, "", &Error{CodeUnavailable, "Python cannot be started: " + err.Error()}
	}
	pl.mu.Lock()
	if pl.closed {
		pl.mu.Unlock()
		p.discard()
		return nil, "", &Error{CodeUnavailable, "Python is shutting down"}
	}
	pl.active[p] = struct{}{}
	pl.mu.Unlock()
	start := time.Now()
	out, logs, err := p.run(ctx.Done(), code, in, timeout, pl.cfg.MemoryMB)
	pl.lastRunMS.Store(time.Since(start).Milliseconds())
	pl.mu.Lock()
	delete(pl.active, p)
	pl.lastUse = time.Now()
	pl.mu.Unlock()
	if err != nil {
		pl.failed.Add(1)
		var e *Error
		if errors.As(err, &e) && e.Code == CodeTimeout {
			pl.timedOut.Add(1)
		}
		if ctx.Err() != nil {
			return nil, logs, ctx.Err()
		}
	}
	return out, logs, err
}

// acquire takes a run slot, waiting briefly if all are taken.
func (pl *Pool) acquire(ctx context.Context) error {
	select {
	case pl.slots <- struct{}{}:
		return nil
	default:
	}
	pl.queued.Add(1)
	defer pl.queued.Add(-1)
	t := time.NewTimer(pl.cfg.QueueWait)
	defer t.Stop()
	select {
	case pl.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		pl.busy.Add(1)
		return &Error{CodeUnavailable, fmt.Sprintf("Python is busy: %d runs are already going", pl.cfg.MaxRuns)}
	}
}

// Reset stops the spares, so the next process starts from the current
// interpreter. Runs in progress are not touched.
func (pl *Pool) Reset() {
	pl.mu.Lock()
	for _, p := range pl.spares {
		p.discard()
	}
	pl.spares = nil
	pl.mu.Unlock()
}

// Drain waits until no run is in progress (at most d) and then stops the spares.
func (pl *Pool) Drain(d time.Duration) error {
	deadline := time.Now().Add(d)
	for len(pl.slots) > 0 {
		if time.Now().After(deadline) {
			return ErrRunsInProcess
		}
		time.Sleep(25 * time.Millisecond)
	}
	pl.Reset()
	return nil
}

// Close kills every process, spare or running.
func (pl *Pool) Close() {
	pl.mu.Lock()
	if pl.closed {
		pl.mu.Unlock()
		return
	}
	pl.closed = true
	close(pl.stop)
	for _, p := range pl.spares {
		p.discard()
	}
	pl.spares = nil
	for p := range pl.active {
		p.discard()
	}
	pl.mu.Unlock()
	pl.wg.Wait()
}
