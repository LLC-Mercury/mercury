package sandbox

import (
	"context"
	"errors"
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
	res, err := s.Run(context.Background(), `async function main() {
		const std = await import('qjs:std');
		const os = await import('qjs:os');
		const out = {};
		try { out.read = std.loadFile('/secret.txt') } catch (e) { out.read = 'error' }
		try { out.write = std.open('/w.txt', 'w') ? 'opened' : 'refused' } catch (e) { out.write = 'error' }
		try { out.list = os.readdir('/')[0].length } catch (e) { out.list = 'error' }
		out.env = std.getenv('PATH') ?? null;
		out.fetch = typeof fetch;
		return out;
	}`, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	o := res.Output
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
