package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"mercury/internal/testenv"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func newBox(t *testing.T) *Sandbox {
	t.Helper()
	dir := t.TempDir()
	s, err := New(dir, 4)
	if err != nil {
		t.Fatal(err)
	}
	// The first run compiles the module (0.4 s; many seconds under the race
	// detector, longer than a run's own time limit), so it happens here.
	s.Warm()
	return s
}

func kindOf(err error) string {
	var ce *CodeError
	if errors.As(err, &ce) {
		return ce.Kind
	}
	return ""
}

func TestRun(t *testing.T) {
	s := newBox(t)
	ctx := context.Background()

	res, err := s.Run(ctx, `function main(input) {
		console.log("got", input.items.length);
		return { total: input.items.reduce((a, b) => a + b, 0), city: input.city.toUpperCase() };
	}`, map[string]any{"items": []any{1, 2, 3.5}, "city": "Самарканд"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Output["total"] != 6.5 || res.Output["city"] != "САМАРКАНД" {
		t.Fatalf("output %#v", res.Output)
	}
	if !strings.Contains(res.Logs, "got 3") {
		t.Fatalf("logs %q", res.Logs)
	}

	res, err = s.Run(ctx, `async function main() { const x = await Promise.resolve(41); return { x: x + 1 } }`, nil, 0)
	if err != nil || res.Output["x"] != 42.0 {
		t.Fatalf("async: %v %#v", err, res.Output)
	}

	cases := []struct {
		name, code, kind string
	}{
		{"syntax", `function main( { return {} }`, "syntax"},
		{"throw", `function main() { throw new Error("boom") }`, "exception"},
		{"no main", `const x = 1`, "exception"},
		{"not object", `function main() { return 5 }`, "result"},
		{"memory", `function main() { let a = []; for (;;) a.push("x".repeat(1e6)) }`, "memory"},
		{"recursion", `function f() { return f() + 1 } function main() { return { v: f() } }`, "memory"},
	}
	for _, c := range cases {
		if c.name == "memory" && testenv.Race {
			continue // filling 64 MB string by string takes longer than the 5 s limit under the race detector
		}
		_, err := s.Run(ctx, c.code, nil, 0)
		if kindOf(err) != c.kind {
			t.Errorf("%s: want %s, got %v", c.name, c.kind, err)
		}
	}

	start := time.Now()
	_, err = s.Run(ctx, `function main() { for (;;) {} }`, nil, 300*time.Millisecond)
	if kindOf(err) != "timeout" || time.Since(start) > 5*time.Second {
		t.Fatalf("timeout: %v after %v", err, time.Since(start))
	}

	// The sandbox still works after a run was killed.
	res, err = s.Run(ctx, `function main() { return { ok: true } }`, nil, 0)
	if err != nil || res.Output["ok"] != true {
		t.Fatalf("after timeout: %v", err)
	}
}

func TestNoFilesOrNetwork(t *testing.T) {
	s := newBox(t)
	secret := filepath.Join(t.TempDir(), "secret.txt")
	os.WriteFile(secret, []byte("top secret"), 0o600)
	// Defense in depth: the prelude is skipped, so the engine's modules are
	// reachable, and the empty WASI root and environment must still hold.
	raw, err := s.eval(context.Background(), `JSON.stringify(await (async function main() {
		const std = await import('qjs:std');
		const os = await import('qjs:os');
		const out = {};
		try { out.read = std.loadFile('/secret.txt') } catch (e) { out.read = 'error' }
		try { out.write = std.open('/w.txt', 'w') ? 'opened' : 'refused' } catch (e) { out.write = 'error' }
		try { out.list = os.readdir('/')[0].length } catch (e) { out.list = 'error' }
		out.env = std.getenv('PATH') ?? null;
		out.fetch = typeof fetch;
		return out;
	})())`, &capped{max: 100})
	if err != nil {
		t.Fatal(err)
	}
	var o map[string]any
	if err := json.Unmarshal([]byte(raw), &o); err != nil {
		t.Fatal(err)
	}
	if o["read"] != nil && o["read"] != "error" || o["write"] == "opened" || o["list"] != 0.0 || o["env"] != nil || o["fetch"] != "undefined" {
		t.Fatalf("sandbox leaks: %#v", o)
	}
}

func TestConcurrent(t *testing.T) {
	s := newBox(t)
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res, err := s.Run(context.Background(), `function main(i) { return { v: i.n * 2 } }`, map[string]any{"n": i}, 0)
			if err == nil && res.Output["v"] != float64(i*2) {
				err = errors.New("wrong result")
			}
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestCapMemory(t *testing.T) {
	out, err := capMemory(rawWasm, MemoryPages)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) < len(rawWasm) {
		t.Fatal("module shrank")
	}
	if _, err := capMemory([]byte("nope"), 1); err == nil {
		t.Fatal("accepted junk")
	}
}

// TestNoLeak: a thousand runs leave the heap where it was. Before closeWazero
// every run left its WASI module behind (about 11 MB per thousand).
func TestNoLeak(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	s := newBox(t)
	batch := func(n int) {
		var wg sync.WaitGroup
		for w := 0; w < 4; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < n/4; i++ {
					if _, err := s.Run(context.Background(), `function main(i) { return { v: i.n } }`, map[string]any{"n": i}, 0); err != nil {
						t.Error(err)
						return
					}
				}
			}()
		}
		wg.Wait()
	}
	heap := func() uint64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	batch(40)
	before := heap()
	batch(1000)
	if grew := int64(heap()) - int64(before); grew > 4<<20 {
		t.Fatalf("the heap grew by %d KB over 1000 runs", grew>>10)
	}
}

func TestTimersStopAtTheRunTimeout(t *testing.T) {
	s := newBox(t)
	s.Warm()
	for name, code := range map[string]string{
		"timeout":  `async function main(){ await new Promise(r=>setTimeout(r, 60000)); return {} }`,
		"interval": `async function main(){ await new Promise(r=>setInterval(()=>{}, 60000)); return {} }`,
		"huge":     `async function main(){ await new Promise(r=>setTimeout(r, 2147483647)); return {} }`,
	} {
		start := time.Now()
		_, err := s.Run(context.Background(), code, nil, time.Second)
		if el := time.Since(start); el > 4*time.Second {
			t.Errorf("%s: returned after %v", name, el)
		}
		if kindOf(err) != "timeout" {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	// The slots are free again, and a short timer still works.
	res, err := s.Run(context.Background(), `async function main(){ await new Promise(r=>setTimeout(r, 20)); return {ok: 1} }`, nil, 0)
	if err != nil || res.Output["ok"] != 1.0 {
		t.Fatalf("%v %v", res, err)
	}
}

func TestHostModulesUnreachable(t *testing.T) {
	s := newBox(t)
	cases := map[string]string{
		"os global":     `function main() { os.sleep(60000); return {} }`,
		"globalThis.os": `function main() { globalThis.os.sleep(60000); return {} }`,
		"std global":    `function main() { return { v: std.getenv("PATH") } }`,
		"std.loadFile":  `function main() { return { v: std.loadFile("/etc/passwd") } }`,
		"bjson":         `function main() { return { v: typeof bjson.read } }`,
		"os.setTimeout": `function main() { os.setTimeout(() => {}, 1); return {} }`,
		"import os":     `async function main() { const m = await import('os'); m.sleep(60000); return {} }`,
		"import qjs:os": `async function main() { const m = await import('qjs:os'); m.sleep(60000); return {} }`,
		"import spaced": `async function main() { const m = await import /* x */ ('qjs:std'); return {} }`,
		"eval import":   `async function main() { const m = await eval("imp" + "ort('qjs:os')"); m.sleep(60000); return {} }`,
		"Function":      `async function main() { const m = await new Function("return imp" + "ort('qjs:os')")(); return {} }`,
		"ctor":          `async function main() { const m = await (function(){}).constructor("return imp" + "ort('qjs:os')")(); return {} }`,
		"async ctor":    `async function main() { const C = Object.getPrototypeOf(async function(){}).constructor; await C("await imp" + "ort('qjs:os')")(); return {} }`,
		"string timer":  `function main() { setTimeout("os.sleep(60000)", 1); return {} }`,
	}
	for name, code := range cases {
		start := time.Now()
		_, err := s.Run(context.Background(), code, nil, 300*time.Millisecond)
		if err == nil {
			t.Errorf("%s: expected an error", name)
		}
		if k := kindOf(err); k == "timeout" || time.Since(start) > 2*time.Second {
			t.Errorf("%s: reached a blocking call: %v after %v", name, err, time.Since(start))
		}
	}
	// The host globals are plain undefined for feature checks.
	res, err := s.Run(context.Background(), `function main() { return { os: typeof os, std: typeof std, bjson: typeof bjson, st: typeof setTimeout } }`, nil, 0)
	if err != nil || res.Output["os"] != "undefined" || res.Output["std"] != "undefined" || res.Output["bjson"] != "undefined" || res.Output["st"] != "function" {
		t.Fatalf("%v %#v", err, res.Output)
	}
}

func TestTimersAndConsoleStillWork(t *testing.T) {
	s := newBox(t)
	res, err := s.Run(context.Background(), `async function main() {
		console.log("before");
		await new Promise(r => setTimeout(r, 50));
		let n = 0;
		await new Promise(r => { const id = setInterval(() => { if (++n == 3) { clearInterval(id); r(); } }, 10); });
		console.log("after");
		return { n };
	}`, nil, 2*time.Second)
	if err != nil || res.Output["n"] != 3.0 || !strings.Contains(res.Logs, "before") || !strings.Contains(res.Logs, "after") {
		t.Fatalf("%v %#v %q", err, res.Output, res.Logs)
	}
}

// A blocking host call that is still reachable (the prelude is skipped here
// on purpose) must not hold the caller or the pool slot past the deadline.
func TestHardDeadline(t *testing.T) {
	s := newBox(t)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := s.eval(ctx, `os.sleep(5000); 'done'`, &capped{max: 100})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
	if n := s.stuck.Load(); n != 1 {
		t.Fatalf("stuck = %d", n)
	}
	// The abandoned goroutine returns once the sleep ends and the counter drops.
	deadline := time.Now().Add(8 * time.Second)
	for s.stuck.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if n := s.stuck.Load(); n != 0 {
		t.Fatalf("stuck = %d after the sleep ended", n)
	}
}

func TestPoolSurvivesBlockedRuns(t *testing.T) {
	s := newBox(t) // 4 slots
	s.Warm()
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			_, err := s.eval(ctx, `os.sleep(3000)`, &capped{max: 100})
			if err == nil {
				t.Error("expected a deadline error")
			}
		}()
	}
	wg.Wait()
	start := time.Now()
	res, err := s.Run(context.Background(), `function main() { return { ok: true } }`, nil, 0)
	if err != nil || res.Output["ok"] != true || time.Since(start) > time.Second {
		t.Fatalf("%v %#v after %v", err, res.Output, time.Since(start))
	}
}

func TestSleepScriptsDoNotFillThePool(t *testing.T) {
	s := newBox(t) // 4 slots
	s.Warm()
	var wg sync.WaitGroup
	start := time.Now()
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Run(context.Background(), `function main() { os.sleep(3600000); return {v:1} }`, nil, 300*time.Millisecond)
			if err == nil {
				t.Error("expected an error")
			}
		}()
	}
	wg.Wait()
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("sleepers took %v", d)
	}
	start = time.Now()
	if _, err := s.Run(context.Background(), `function main() { return {} }`, nil, 0); err != nil || time.Since(start) > time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
	// The same through async sleep and a long timer.
	_, err := s.Run(context.Background(), `async function main() { await new Promise(r => setTimeout(r, 3600000)); return {} }`, nil, 300*time.Millisecond)
	if kindOf(err) != "timeout" {
		t.Fatalf("%v", err)
	}
}
