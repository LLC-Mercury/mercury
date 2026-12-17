package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// Extism plugins. An Extism PDK (Rust, Go, JS, ...) builds a module that
// imports the "extism:host/env" functions and exports one function per
// feature: it takes no arguments, reads its input with input_*, writes the
// result with output_set and returns 0 (or reports an error with error_set).
//
// We implement that ABI ourselves instead of linking the official Go SDK:
// the SDK sends HTTP through its own client (it would bypass the egress guard
// and the allow-list) and brings a runtime of its own, while the ABI is a
// couple dozen tiny functions. Here every byte the plugin shares with the host
// lives in a Go-side arena that has the plugin's memory cap, HTTP goes
// through hostState.fetch (the same allow-list and egress client as Mercury's
// ABI), and there are no files, no environment and no host functions of the
// plugin's own ("extism:host/user" imports fail to link).
const extismModule = "extism:host/env"

// extismVarLimit caps the plugin's variables (var_set) in bytes.
const extismVarLimit = 1 << 20

// extismTrap is the panic a host function raises to stop the call; the reason
// is in hostState.fail.
type extismTrap struct{}

// isExtism tells whether a module imports the Extism host functions.
func isExtism(m wazero.CompiledModule) bool {
	for _, f := range m.ImportedFunctions() {
		if mod, _, ok := f.Import(); ok && mod == extismModule {
			return true
		}
	}
	return false
}

// extismExports lists the exports a tool may name: functions without
// parameters that return one i32. Names starting with "_" are internal.
func extismExports(m wazero.CompiledModule) []string {
	var out []string
	for name, f := range m.ExportedFunctions() {
		rs := f.ResultTypes()
		if len(f.ParamTypes()) == 0 && len(rs) == 1 && rs[0] == api.ValueTypeI32 && !strings.HasPrefix(name, "_") {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// extismState is one call's view of the Extism kernel.
type extismState struct {
	h      *hostState
	input  []byte
	config map[string]string

	// The arena holds the blocks plugin and host share. Offsets index it
	// directly; offset 0 is "nothing". It never outgrows the memory cap.
	arena  []byte
	top    uint64
	limit  uint64
	blocks map[uint64]uint64 // offset -> length

	output    []byte
	outputSet bool
	errMsg    string
	errSet    bool
	vars      map[string][]byte
	varBytes  int
	status    int32
	headers   uint64
}

const arenaBase = 16

func newExtismState(h *hostState, input []byte, config map[string]string) *extismState {
	return &extismState{
		h: h, input: input, config: config,
		arena: make([]byte, arenaBase), top: arenaBase,
		limit:  uint64(h.run.pages) * 65536,
		blocks: map[uint64]uint64{},
		vars:   map[string][]byte{},
	}
}

func (x *extismState) stop(code, detail string) {
	if x.h.fail == nil {
		x.h.fail = &Failure{Code: code, Detail: detail}
	}
	panic(extismTrap{})
}

func (x *extismState) alloc(n uint64) uint64 {
	if n > x.limit || x.top+((n+7)&^7)+8 > x.limit {
		x.stop("plugin_memory", fmt.Sprintf("the plugin used more than its memory limit (%d MiB)", x.limit>>20))
	}
	size := (n + 7) &^ 7
	if size == 0 {
		size = 8
	}
	off := x.top
	x.arena = append(x.arena, make([]byte, size)...)
	x.top += size
	x.blocks[off] = n
	return off
}

// free releases a block; only the topmost one gives its space back.
func (x *extismState) free(off uint64) {
	n, ok := x.blocks[off]
	if !ok {
		return
	}
	delete(x.blocks, off)
	size := (n + 7) &^ 7
	if size == 0 {
		size = 8
	}
	if off+size == x.top {
		x.top = off
		x.arena = x.arena[:off]
	}
}

// span checks that [off, off+n) lies in the arena.
func (x *extismState) span(off, n uint64) []byte {
	if off < arenaBase || off+n < off || off+n > x.top {
		x.stop("plugin_trap", "the plugin used a bad memory address")
	}
	return x.arena[off : off+n]
}

// block returns the bytes of the block at off (nil for offset 0).
func (x *extismState) block(off uint64) []byte {
	if off == 0 {
		return nil
	}
	n, ok := x.blocks[off]
	if !ok {
		x.stop("plugin_trap", "the plugin used a memory block that does not exist")
	}
	return x.arena[off : off+n]
}

func (x *extismState) put(b []byte) uint64 {
	off := x.alloc(uint64(len(b)))
	copy(x.arena[off:], b)
	return off
}

// inputAt reads the call's input like input_load_*.
func (x *extismState) inputAt(off, n uint64) []byte {
	if off+n < off || off+n > uint64(len(x.input)) {
		x.stop("plugin_trap", "the plugin read past its input")
	}
	return x.input[off : off+n]
}

func le64(b []byte) uint64 {
	var v uint64
	for i := 7; i >= 0; i-- {
		v = v<<8 | uint64(b[i])
	}
	return v
}

func put64(b []byte, v uint64) {
	for i := 0; i < 8; i++ {
		b[i] = byte(v >> (8 * i)) //nolint:gosec // wasm ABI: guest values are cut to the width the call asks for
	}
}

// install registers the host functions as module "extism:host/env".
func (x *extismState) install(ctx context.Context, wr wazero.Runtime) error {
	i32, i64 := api.ValueTypeI32, api.ValueTypeI64
	b := wr.NewHostModuleBuilder(extismModule)
	def := func(name string, params, results []api.ValueType, f func(s []uint64)) {
		b.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, _ api.Module, s []uint64) { f(s) }), params, results).Export(name)
	}
	one := func(t api.ValueType) []api.ValueType { return []api.ValueType{t} }

	def("input_length", nil, one(i64), func(s []uint64) { s[0] = uint64(len(x.input)) })
	def("input_load_u8", one(i64), one(i32), func(s []uint64) { s[0] = uint64(x.inputAt(s[0], 1)[0]) })
	def("input_load_u64", one(i64), one(i64), func(s []uint64) { s[0] = le64(x.inputAt(s[0], 8)) })
	def("alloc", one(i64), one(i64), func(s []uint64) { s[0] = x.alloc(s[0]) })
	def("free", one(i64), nil, func(s []uint64) { x.free(s[0]) })
	def("length", one(i64), one(i64), func(s []uint64) { s[0] = x.blocks[s[0]] })
	def("length_unsafe", one(i64), one(i64), func(s []uint64) { s[0] = x.blocks[s[0]] })
	def("load_u8", one(i64), one(i32), func(s []uint64) { s[0] = uint64(x.span(s[0], 1)[0]) })
	def("load_u64", one(i64), one(i64), func(s []uint64) { s[0] = le64(x.span(s[0], 8)) })
	def("store_u8", []api.ValueType{i64, i32}, nil, func(s []uint64) { x.span(s[0], 1)[0] = byte(s[1]) }) //nolint:gosec // wasm ABI: guest values are cut to the width the call asks for
	def("store_u64", []api.ValueType{i64, i64}, nil, func(s []uint64) { put64(x.span(s[0], 8), s[1]) })

	def("output_set", []api.ValueType{i64, i64}, nil, func(s []uint64) {
		if s[1] > pluginMaxOutput {
			x.h.outOver = true
			x.stop("plugin_output", "the plugin's result is larger than 4 MB")
		}
		x.output = append(x.output[:0], x.span(s[0], s[1])...)
		x.outputSet = true
	})
	def("error_set", one(i64), nil, func(s []uint64) {
		if s[0] == 0 {
			x.errMsg, x.errSet = "", false
			return
		}
		msg := x.block(s[0])
		if len(msg) > 2000 {
			msg = msg[:2000]
		}
		x.errMsg, x.errSet = strings.ToValidUTF8(string(msg), ""), true
	})

	def("config_get", one(i64), one(i64), func(s []uint64) {
		v, ok := x.config[string(x.block(s[0]))]
		if !ok {
			s[0] = 0
			return
		}
		s[0] = x.put([]byte(v))
	})
	def("var_get", one(i64), one(i64), func(s []uint64) {
		v, ok := x.vars[string(x.block(s[0]))]
		if !ok {
			s[0] = 0
			return
		}
		s[0] = x.put(v)
	})
	def("var_set", []api.ValueType{i64, i64}, nil, func(s []uint64) {
		key := string(x.block(s[0]))
		old := x.vars[key]
		if s[1] == 0 {
			x.varBytes -= len(key) + len(old)
			delete(x.vars, key)
			return
		}
		val := append([]byte(nil), x.block(s[1])...)
		grow := len(val) - len(old)
		if _, had := x.vars[key]; !had {
			grow += len(key)
		}
		if x.varBytes+grow > extismVarLimit {
			x.stop("plugin_memory", "the plugin's variables are larger than 1 MB")
		}
		x.varBytes += grow
		x.vars[key] = val
	})

	for i, name := range []string{"log_debug", "log_info", "log_warn", "log_error", "log_trace"} {
		level := []string{"debug", "info", "warn", "error", "debug"}[i]
		def(name, one(i64), nil, func(s []uint64) { _, _ = fmt.Fprintf(x.h.logs, "[%s] %s\n", level, x.block(s[0])) })
	}
	def("get_log_level", nil, one(i32), func(s []uint64) { s[0] = 1 })

	def("http_request", []api.ValueType{i64, i64}, one(i64), func(s []uint64) { s[0] = x.httpRequest(s[0], s[1]) })
	def("http_status_code", nil, one(i32), func(s []uint64) { s[0] = api.EncodeI32(x.status) })
	def("http_headers", nil, one(i64), func(s []uint64) { s[0] = x.headers })

	_, err := b.Instantiate(ctx)
	return err
}

// httpRequest handles http_request(request, body): the request is the JSON
// {"method", "url", "header"}. It returns the response body's block (0 when
// empty). A refused request or a failure stops the call, as in Extism.
func (x *extismState) httpRequest(reqOff, bodyOff uint64) uint64 {
	var req struct {
		Method string            `json:"method"`
		URL    string            `json:"url"`
		Header map[string]string `json:"header"`
	}
	dec := json.NewDecoder(bytes.NewReader(x.block(reqOff)))
	if err := dec.Decode(&req); err != nil {
		x.stop("plugin_http", "the plugin's HTTP request is not valid JSON")
	}
	var body []byte
	if bodyOff != 0 {
		if body = x.block(bodyOff); len(body) > pluginMaxReqBody {
			x.stop("plugin_http", "the request body is larger than 1 MB")
		}
	}
	f := x.h.fetch(pluginHTTPRequest{Method: req.Method, URL: req.URL, Headers: req.Header}, body)
	switch {
	case f.err != "":
		x.stop("plugin_http", f.err)
	case f.truncated:
		x.stop("plugin_http", "the response is larger than 2 MB")
	}
	x.status = int32(f.status) //nolint:gosec // wasm ABI: guest values are cut to the width the call asks for
	hj, _ := json.Marshal(f.headers)
	x.headers = x.put(hj)
	if len(f.body) == 0 {
		return 0
	}
	return x.put(f.body)
}

// outcome reads what a finished function left: the error message, or "" for
// success (then the output is in h.out).
func (x *extismState) outcome(vals []uint64) string {
	code := int32(0)
	if len(vals) > 0 {
		code = api.DecodeI32(vals[0])
	}
	if x.errSet || code != 0 {
		msg := strings.TrimSpace(x.errMsg)
		if msg == "" {
			msg = fmt.Sprintf("the plugin function failed with code %d", code)
		}
		return msg
	}
	x.h.out.Write(x.output)
	return ""
}
