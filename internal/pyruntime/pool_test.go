package pyruntime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakePool is a pool whose "interpreter" is the test binary itself.
func fakePool(t *testing.T, cfg PoolConfig) *Pool {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Interpreter = func() string { return exe }
	cfg.TmpDir = filepath.Join(t.TempDir(), "tmp")
	if cfg.StartTimeout == 0 {
		cfg.StartTimeout = 20 * time.Second
	}
	pl := NewPool(cfg)
	t.Cleanup(pl.Close)
	return pl
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if ok() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func codeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func TestPoolOneRunPerProcess(t *testing.T) {
	pl := fakePool(t, PoolConfig{Warm: 2, MaxRuns: 4})
	pl.Warm()
	waitFor(t, "two spares", func() bool { return pl.Stats().Warm == 2 })
	pids := map[float64]bool{}
	for i := 0; i < 5; i++ {
		out, _, err := pl.Run(context.Background(), "pid", nil, 10*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		pids[out["pid"].(float64)] = true
	}
	if len(pids) != 5 {
		t.Fatalf("processes were reused: %v", pids)
	}
	// The pool refills in the background.
	waitFor(t, "refill", func() bool { return pl.Stats().Warm == 2 })
	if s := pl.Stats(); s.Runs != 5 || s.Started < 7 {
		t.Fatalf("stats %+v", s)
	}
}

func TestPoolRunsWithoutSpares(t *testing.T) {
	pl := fakePool(t, PoolConfig{Warm: 0, MaxRuns: 2})
	out, _, err := pl.Run(context.Background(), "echo", map[string]any{"a": 1}, time.Second*10)
	if err != nil || out["a"] != float64(1) {
		t.Fatalf("%v %v", out, err)
	}
	if pl.Stats().Warm != 0 {
		t.Fatal("a pool with no spares started one")
	}
}

func TestPoolBusy(t *testing.T) {
	pl := fakePool(t, PoolConfig{Warm: 1, MaxRuns: 2, QueueWait: 100 * time.Millisecond})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, _ = pl.Run(context.Background(), "sleep", nil, 3*time.Second)
		}()
	}
	waitFor(t, "two runs", func() bool { return pl.Stats().Running == 2 })
	_, _, err := pl.Run(context.Background(), "pid", nil, time.Second)
	if codeOf(err) != CodeUnavailable || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("want the busy error, got %v", err)
	}
	if pl.Stats().Busy != 1 {
		t.Fatalf("%+v", pl.Stats())
	}
	wg.Wait()
	if _, _, err := pl.Run(context.Background(), "pid", nil, 10*time.Second); err != nil {
		t.Fatalf("after the others ended: %v", err)
	}
}

func TestPoolTimeoutKillsProcess(t *testing.T) {
	pl := fakePool(t, PoolConfig{Warm: 0, MaxRuns: 2})
	start := time.Now()
	_, logs, err := pl.Run(context.Background(), "sleep", nil, 300*time.Millisecond)
	if codeOf(err) != CodeTimeout {
		t.Fatalf("want a timeout, got %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("the run was not stopped at its timeout")
	}
	if !strings.Contains(logs, "before sleeping") {
		t.Fatalf("the log of a killed run is lost: %q", logs)
	}
	if pl.Stats().TimedOut != 1 {
		t.Fatalf("%+v", pl.Stats())
	}
}

func TestPoolProcessGoneAndFolderRemoved(t *testing.T) {
	pl := fakePool(t, PoolConfig{Warm: 0, MaxRuns: 2})
	_, _, err := pl.Run(context.Background(), "crash", nil, 10*time.Second)
	if codeOf(err) != CodeError || !strings.Contains(err.Error(), "without an answer") {
		t.Fatalf("%v", err)
	}
	out, _, err := pl.Run(context.Background(), "cwd", nil, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if out["secret"] != "" {
		t.Fatal("a Mercury secret reached the process")
	}
	cwd := out["cwd"].(string)
	if !strings.HasPrefix(cwd, pl.cfg.TmpDir) {
		t.Fatalf("working directory %q is not under the pool's temp folder", cwd)
	}
	waitFor(t, "temp folders removed", func() bool {
		es, _ := os.ReadDir(pl.cfg.TmpDir)
		return len(es) == 0
	})
}

// A process killed from outside is not blamed on memory without evidence.
func TestPoolKilledProcessIsNotBlamedOnMemory(t *testing.T) {
	pl := fakePool(t, PoolConfig{Warm: 0, MaxRuns: 2, MemoryMB: 256})
	_, _, err := pl.Run(context.Background(), "selfkill", nil, 10*time.Second)
	if codeOf(err) != CodeError {
		t.Fatalf("%v", err)
	}
	if strings.Contains(err.Error(), "probably") || strings.Contains(err.Error(), "ran out of memory") {
		t.Fatalf("blamed on memory without evidence: %v", err)
	}
}

func TestStopMessage(t *testing.T) {
	if m := stopMessage(nil, "MemoryError", 256); !strings.Contains(m, "ran out of memory (the limit is 256 MB)") {
		t.Fatalf("evidence from the process: %q", m)
	}
	if m := stopMessage(nil, "", 256); strings.Contains(m, "out of memory") || !strings.Contains(m, "stopped without an answer") {
		t.Fatalf("no evidence: %q", m)
	}
	if m := stopMessage(nil, "boom", 0); m != "the Python process stopped without an answer: boom" {
		t.Fatalf("stderr: %q", m)
	}
}

func TestPoolErrorsAndLogs(t *testing.T) {
	pl := fakePool(t, PoolConfig{Warm: 0, MaxRuns: 2})
	_, _, err := pl.Run(context.Background(), "error", nil, 10*time.Second)
	if codeOf(err) != CodeError || err.Error() != "ZeroDivisionError: x" {
		t.Fatalf("%v", err)
	}
	_, _, err = pl.Run(context.Background(), "badreply", nil, 10*time.Second)
	if codeOf(err) != CodeError {
		t.Fatalf("%v", err)
	}
	_, logs, err := pl.Run(context.Background(), "log:hello\n", nil, 10*time.Second)
	if err != nil || logs != "hello\n" {
		t.Fatalf("%q %v", logs, err)
	}
	if _, _, err := pl.Run(context.Background(), strings.Repeat("x", maxJob+1), nil, time.Second); codeOf(err) != CodeError {
		t.Fatalf("a job over 8 MB: %v", err)
	}
}

func TestPoolTimeoutIsClamped(t *testing.T) {
	pl := fakePool(t, PoolConfig{Warm: 0, MaxRuns: 1})
	// Under the minimum a run still gets 100 ms, not 0: this one answers at once.
	if _, _, err := pl.Run(context.Background(), "echo", nil, time.Nanosecond); err != nil {
		// The process start is not part of the timeout; the echo is quick.
		t.Fatalf("%v", err)
	}
}

func TestPoolCloseKillsEverything(t *testing.T) {
	pl := fakePool(t, PoolConfig{Warm: 2, MaxRuns: 2})
	pl.Warm()
	waitFor(t, "spares", func() bool { return pl.Stats().Warm == 2 })
	errc := make(chan error, 1)
	go func() {
		_, _, err := pl.Run(context.Background(), "sleep", nil, 30*time.Second)
		errc <- err
	}()
	waitFor(t, "run", func() bool { return pl.Stats().Running == 1 })
	pl.Close()
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("a run survived Close")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not end the run")
	}
	if _, _, err := pl.Run(context.Background(), "pid", nil, time.Second); codeOf(err) != CodeUnavailable {
		t.Fatalf("after Close: %v", err)
	}
	waitFor(t, "folders removed", func() bool {
		es, _ := os.ReadDir(pl.cfg.TmpDir)
		return len(es) == 0
	})
}

func TestPoolCancelledContext(t *testing.T) {
	pl := fakePool(t, PoolConfig{Warm: 0, MaxRuns: 2})
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, _, err := pl.Run(ctx, "sleep", nil, 30*time.Second)
		errc <- err
	}()
	waitFor(t, "run", func() bool { return pl.Stats().Running == 1 })
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("%v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the cancelled run was not stopped")
	}
}

func TestPoolIdleSparesRetire(t *testing.T) {
	pl := fakePool(t, PoolConfig{Warm: 1, MaxRuns: 2, IdleRetire: 150 * time.Millisecond})
	pl.Warm()
	waitFor(t, "spare", func() bool { return pl.Stats().Warm == 1 })
	waitFor(t, "retired", func() bool { return pl.Stats().Warm == 0 })
	time.Sleep(200 * time.Millisecond)
	if pl.Stats().Warm != 0 {
		t.Fatal("an idle pool refilled itself")
	}
	if _, _, err := pl.Run(context.Background(), "pid", nil, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "warm again after use", func() bool { return pl.Stats().Warm == 1 })
}
