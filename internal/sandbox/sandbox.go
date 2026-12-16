// Package sandbox runs untrusted JavaScript from flow Code nodes.
//
// The engine is QuickJS compiled to WebAssembly (qjs.wasm from
// github.com/fastschema/qjs, MIT, see LICENSE-qjs), run by wazero. Isolation:
//   - memory: the module's linear memory gets a hard maximum written into its
//     memory section, so a script that allocates too much gets "out of memory"
//     instead of growing the server;
//   - time: wazero closes the module when the run's context ends;
//   - files: the WASI root is mounted on an empty regular file, so every file
//     operation fails; there is no network and no environment.
//
// Every run gets a fresh runtime (2-4 ms), so nothing leaks between runs.
package sandbox

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/fastschema/qjs"
	"github.com/tetratelabs/wazero"
)

//go:embed qjs.wasm
var rawWasm []byte

const (
	// MemoryPages caps the module's memory: 512 pages of 64 KiB = 32 MiB.
	MemoryPages = 512
	// DefaultTimeout and MaxTimeout bound one run.
	DefaultTimeout = 5 * time.Second
	MaxTimeout     = 30 * time.Second
	// MaxCode bounds the script, MaxInput and MaxOutput the JSON crossing over.
	MaxCode   = 100_000
	MaxInput  = 4 << 20
	MaxOutput = 4 << 20
	// MaxLogs bounds what console.log keeps.
	MaxLogs = 8 << 10
)

// CodeError is a problem in the script itself: a syntax error, an exception,
// running out of memory or time, or a result that is not an object.
type CodeError struct {
	Kind    string // syntax, exception, memory, timeout, result
	Message string
}

func (e *CodeError) Error() string { return e.Message }

// Result is what a script returned and printed.
type Result struct {
	Output map[string]any
	Logs   string
}

// Sandbox runs scripts with a bounded number at once.
type Sandbox struct {
	root string
	wasm []byte
	sem  chan struct{}

	warm sync.Once
}

// New prepares a sandbox. dir is a folder the server owns; an empty file is
// created there to serve as the scripts' (unusable) file system root.
func New(dir string, concurrency int) (*Sandbox, error) {
	if concurrency <= 0 {
		concurrency = 4
	}
	wasm, err := capMemory(rawWasm, MemoryPages)
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	root := filepath.Join(dir, "sandbox-root")
	if fi, err := os.Stat(root); err != nil || fi.IsDir() {
		if fi != nil && fi.IsDir() {
			return nil, fmt.Errorf("sandbox: %s must be a file, not a folder", root)
		}
		if err := os.WriteFile(root, nil, 0o400); err != nil {
			return nil, fmt.Errorf("sandbox: %w", err)
		}
	}
	return &Sandbox{root: root, wasm: wasm, sem: make(chan struct{}, concurrency)}, nil
}

// Warm compiles the module ahead of the first run (about 0.4 s).
func (s *Sandbox) Warm() {
	s.warm.Do(func() {
		_, _ = s.Run(context.Background(), "function main() { return {} }", nil, time.Minute)
	})
}

// Run calls the script's main(input) and returns its result. The script may
// define main as async. timeout of 0 means DefaultTimeout.
func (s *Sandbox) Run(ctx context.Context, code string, input map[string]any, timeout time.Duration) (Result, error) {
	if len(code) > MaxCode {
		return Result{}, &CodeError{Kind: "syntax", Message: fmt.Sprintf("the code is longer than %d characters", MaxCode)}
	}
	if input == nil {
		input = map[string]any{}
	}
	in, err := json.Marshal(input)
	if err != nil {
		return Result{}, &CodeError{Kind: "result", Message: "the input cannot be turned into JSON: " + err.Error()}
	}
	if len(in) > MaxInput {
		return Result{}, &CodeError{Kind: "result", Message: "the input is larger than 4 MB"}
	}
	switch {
	case timeout <= 0:
		timeout = DefaultTimeout
	case timeout > MaxTimeout:
		timeout = MaxTimeout
	}
	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
	defer func() { <-s.sem }()

	// The input reaches the script as a JS string literal: JSON text is one.
	literal, _ := json.Marshal(string(in))
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	script := timerPrelude(timeout) + code + "\n;\nif (typeof main !== 'function') { throw new Error('define function main(input) that returns an object'); }\n" +
		"JSON.stringify(await main(JSON.parse(" + string(literal) + ")) ?? null);\n"

	logs := &capped{max: MaxLogs}
	out, err := s.eval(runCtx, script, logs)
	res := Result{Logs: logs.String()}
	if err != nil {
		switch {
		case ctx.Err() != nil:
			return res, ctx.Err()
		case runCtx.Err() != nil:
			return res, &CodeError{Kind: "timeout", Message: fmt.Sprintf("the code ran longer than %s", timeout)}
		}
		return res, err
	}
	if len(out) > MaxOutput {
		return res, &CodeError{Kind: "result", Message: "the result is larger than 4 MB"}
	}
	var v any
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return res, &CodeError{Kind: "result", Message: "main returned something that is not JSON"}
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return res, &CodeError{Kind: "result", Message: "main must return an object, for example { result: 42 }"}
	}
	res.Output = obj
	return res, nil
}

// timerPrelude is one line (so line numbers of the script stay right) that
// wraps setTimeout and setInterval: QuickJS sleeps in the host for a timer,
// and the host cannot be interrupted, so no delay may outlast the run.
func timerPrelude(timeout time.Duration) string {
	return fmt.Sprintf(`(function(g,end){for(const n of ['setTimeout','setInterval']){const o=g[n];if(typeof o!=='function')continue;`+
		`g[n]=function(f,d,...a){d=Number(d);if(!(d>0))d=0;return o.call(g,f,Math.min(d,Math.max(end-Date.now(),0)),...a)}}})(globalThis,Date.now()+%d);`,
		timeout.Milliseconds())
}

// eval runs one script in a fresh runtime. The qjs package panics when the
// module is closed under it (the deadline), so panics become errors here.
func (s *Sandbox) eval(ctx context.Context, script string, logs *capped) (out string, err error) {
	defer func() {
		if r := recover(); r != nil {
			if ctx.Err() != nil {
				err = ctx.Err()
				return
			}
			msg := fmt.Sprint(r)
			if strings.Contains(msg, "out of bounds memory access") || strings.Contains(msg, "stack") {
				err = &CodeError{Kind: "memory", Message: "the code ran out of stack: too deep recursion"}
				return
			}
			err = fmt.Errorf("sandbox: %v", firstLine(msg))
		}
	}()
	rt, err := qjs.New(qjs.Option{
		CWD:                s.root,
		QuickJSWasmBytes:   s.wasm,
		CloseOnContextDone: true,
		MaxStackSize:       256 << 10,
		Context:            ctx,
		Stdout:             logs,
		Stderr:             logs,
	})
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("sandbox: %w", err)
	}
	defer func() {
		func() {
			defer func() { _ = recover() }()
			rt.Close()
		}()
		closeWazero(rt)
	}()
	v, err := rt.Eval("main.js", qjs.Code(script), qjs.FlagAsync())
	if err != nil {
		return "", codeError(err)
	}
	defer v.Free()
	return v.String(), nil
}

// wazeroRuntime is the type of qjs.Runtime's unexported wrt field.
var wazeroRuntime = reflect.TypeOf((*wazero.Runtime)(nil)).Elem()

// closeWazero closes the wazero runtime under rt. qjs.Runtime.Close closes
// only the JS module, so the WASI and host modules of every run would stay in
// the shared compilation cache for good (about 11 KB a run). qjs v0.0.6 does
// not expose the runtime; TestNoLeak fails if the field ever goes away.
func closeWazero(rt *qjs.Runtime) bool {
	f := reflect.ValueOf(rt).Elem().FieldByName("wrt")
	if !f.IsValid() || f.Type() != wazeroRuntime {
		return false
	}
	w := *(*wazero.Runtime)(unsafe.Pointer(f.UnsafeAddr()))
	if w == nil {
		return false
	}
	_ = w.Close(context.Background())
	return true
}

func codeError(err error) error {
	msg := strings.TrimSpace(err.Error())
	kind := "exception"
	switch {
	case strings.Contains(msg, "out of memory"):
		kind, msg = "memory", "the code used more than 32 MB of memory"
	case strings.Contains(msg, "SyntaxError"):
		kind = "syntax"
	case strings.Contains(msg, "stack overflow"):
		kind, msg = "memory", "the code ran out of stack: too deep recursion"
	}
	if len(msg) > 2000 {
		msg = msg[:2000]
	}
	return &CodeError{Kind: kind, Message: msg}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

// capped keeps the first max bytes written to it.
type capped struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	max  int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := c.max - c.buf.Len(); room > 0 {
		if len(p) > room {
			c.buf.Write(p[:room])
			c.over = true
		} else {
			c.buf.Write(p)
		}
	} else if len(p) > 0 {
		c.over = true
	}
	return len(p), nil
}

func (c *capped) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := strings.ToValidUTF8(c.buf.String(), "")
	for !utf8.ValidString(s) && len(s) > 0 {
		s = s[:len(s)-1]
	}
	if c.over {
		s += "\n…"
	}
	return s
}

// capMemory rewrites the module's single memory so its maximum is pages.
func capMemory(b []byte, pages uint64) ([]byte, error) {
	if len(b) < 8 || string(b[:4]) != "\x00asm" {
		return nil, errors.New("not a wasm module")
	}
	i := 8
	for i < len(b) {
		id := b[i]
		size, j, err := uleb(b, i+1)
		if err != nil {
			return nil, err
		}
		end := j + int(size)
		if end > len(b) {
			return nil, errors.New("truncated wasm section")
		}
		if id != 5 {
			i = end
			continue
		}
		n, k, err := uleb(b, j)
		if err != nil || n != 1 || k >= end {
			return nil, errors.New("expected exactly one memory")
		}
		flags := b[k]
		min, _, err := uleb(b, k+1)
		if err != nil {
			return nil, err
		}
		if flags&^1 != 0 {
			return nil, errors.New("unexpected memory flags")
		}
		if min > pages {
			return nil, errors.New("the module needs more memory than the cap")
		}
		body := append(putUleb(1), 1)
		body = append(body, putUleb(min)...)
		body = append(body, putUleb(pages)...)
		out := make([]byte, 0, len(b)+8)
		out = append(out, b[:i]...)
		out = append(out, 5)
		out = append(out, putUleb(uint64(len(body)))...)
		out = append(out, body...)
		return append(out, b[end:]...), nil
	}
	return nil, errors.New("the module declares no memory")
}

func uleb(b []byte, i int) (uint64, int, error) {
	var r uint64
	var shift uint
	for {
		if i >= len(b) || shift > 63 {
			return 0, i, errors.New("bad LEB128")
		}
		x := b[i]
		i++
		r |= uint64(x&0x7f) << shift
		shift += 7
		if x < 0x80 {
			return r, i, nil
		}
	}
}

func putUleb(v uint64) []byte {
	var out []byte
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if v == 0 {
			return append(out, c)
		}
		out = append(out, c|0x80)
	}
}
