package connector

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"

	"mercury/internal/egress"
)

// The plugin runtime. A plugin is a WebAssembly module (WASI, reactor style)
// that imports a few functions from the module "mercury" and exports `call`
// (and optionally `describe`); see docs/plugins.md. Every call gets a fresh
// wazero runtime and instance, so nothing leaks between calls; compiled
// modules are shared through one compilation cache.
//
//   - memory: the runtime's memory limit (pages of 64 KiB, from the manifest);
//   - time: the call's context, which closes the module when it ends;
//   - files, environment, network: none; the WASI module gets no mounts, no
//     arguments and no environment, and its clocks are wazero's fixed defaults;
//   - HTTP: only the host function, only to the hosts the manifest lists,
//     through the public egress client (private addresses are blocked).
const (
	pluginMaxInput    = 4 << 20
	pluginMaxOutput   = 4 << 20
	pluginMaxLogs     = 8 << 10
	pluginMaxRequests = 10
	pluginMaxReqBody  = 1 << 20
	pluginMaxRespBody = 2 << 20
)

// pluginRun is everything one call needs.
type pluginRun struct {
	wasm    []byte
	sha     string
	export  string // call or describe
	input   []byte
	pages   uint32
	timeout time.Duration
	hosts   []string
	client  *http.Client
	// compileOnly only loads the module (to refuse a broken file at upload).
	compileOnly bool
	// tool, toolInput and config are the call as an Extism module sees it:
	// export <tool> gets toolInput as its input and config through
	// config_get. A Mercury-ABI module ignores them (it gets input).
	tool      string
	toolInput []byte
	config    map[string]string
}

type pluginResult struct {
	output []byte
	logs   string
	// extism tells that the module imports the Extism host functions;
	// exports lists the functions a tool may name (Extism modules only).
	extism  bool
	exports []string
	// toolErr is the message an Extism function reported with error_set (or
	// its failure code): a tool error, not a broken plugin.
	toolErr string
}

type pluginRT struct {
	cache wazero.CompilationCache
	sem   chan struct{}
}

func newPluginRT(concurrency int) *pluginRT {
	if concurrency <= 0 {
		concurrency = 8
	}
	return &pluginRT{cache: wazero.NewCompilationCache(), sem: make(chan struct{}, concurrency)}
}

func (rt *pluginRT) close(ctx context.Context) { _ = rt.cache.Close(ctx) }

// hostMatch tells whether host is allowed by a manifest list: exact names or
// "*.example.com", which matches subdomains (not the bare domain).
func hostMatch(list []string, host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, h := range list {
		if h == host || (strings.HasPrefix(h, "*.") && strings.HasSuffix(host, h[1:]) && len(host) > len(h)-1) {
			return true
		}
	}
	return false
}

// capBuf keeps the first max bytes.
type capBuf struct {
	mu   sync.Mutex
	b    bytes.Buffer
	max  int
	over bool
}

func (c *capBuf) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	room := c.max - c.b.Len()
	switch {
	case room <= 0:
		c.over = true
	case len(p) > room:
		c.b.Write(p[:room])
		c.over = true
	default:
		c.b.Write(p)
	}
	return len(p), nil
}

func (c *capBuf) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := strings.ToValidUTF8(c.b.String(), "")
	if c.over {
		s += "\n…"
	}
	return s
}

// hostState is what the host functions of one call share.
type hostState struct {
	run      *pluginRun
	ctx      context.Context
	out      bytes.Buffer
	outOver  bool
	logs     *capBuf
	resp     []byte
	requests int
	x        *extismState
	// fail is why the host stopped the call (a limit, a blocked request).
	fail error
}

func (rt *pluginRT) run(ctx context.Context, r *pluginRun) (pluginResult, error) {
	select {
	case rt.sem <- struct{}{}:
	case <-ctx.Done():
		return pluginResult{}, ctx.Err()
	}
	defer func() { <-rt.sem }()
	if len(r.input) > pluginMaxInput {
		return pluginResult{}, &Failure{Code: "plugin_input", Detail: "the call's input is larger than 4 MB"}
	}
	runCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	logs := &capBuf{max: pluginMaxLogs}
	st := &hostState{run: r, ctx: runCtx, logs: logs}
	cfg := wazero.NewRuntimeConfig().
		WithCompilationCache(rt.cache).
		WithCloseOnContextDone(true).
		WithMemoryLimitPages(r.pages)
	wr := wazero.NewRuntimeWithConfig(runCtx, cfg)
	defer func() { _ = wr.Close(context.Background()) }()

	res := pluginResult{}
	finish := func(err error) (pluginResult, error) {
		res.output, res.logs = st.out.Bytes(), logs.String()
		if err == nil {
			return res, nil
		}
		switch {
		case ctx.Err() != nil:
			return res, ctx.Err()
		case runCtx.Err() != nil:
			return res, &Failure{Code: "plugin_timeout", Detail: fmt.Sprintf("the plugin ran longer than %s and was stopped", r.timeout)}
		}
		if st.fail != nil {
			return res, st.fail
		}
		var ee *sys.ExitError
		if errors.As(err, &ee) && ee.ExitCode() != 0 {
			return res, &Failure{Code: "plugin_crashed", Detail: crashDetail(res.logs, fmt.Sprintf("the plugin stopped with exit code %d (it may have run out of memory)", ee.ExitCode()))}
		}
		var f *Failure
		if errors.As(err, &f) {
			return res, err
		}
		return res, &Failure{Code: "plugin_trap", Detail: crashDetail(res.logs, firstLineOf(err.Error()))}
	}

	compiled, err := wr.CompileModule(runCtx, r.wasm)
	if err != nil {
		return finish(err)
	}
	res.extism = isExtism(compiled)
	if res.extism {
		res.exports = extismExports(compiled)
	}
	if r.compileOnly {
		return finish(nil)
	}
	export := r.export
	if res.extism {
		if r.tool != "" {
			export = r.tool
		}
		if !contains(res.exports, export) {
			return finish(&Failure{Code: "plugin_no_export", Detail: "the plugin does not export a function " + export + " (it takes no arguments and returns an i32)"})
		}
		st.x = newExtismState(st, r.toolInput, r.config)
		if st.x.input == nil {
			st.x.input = r.input
		}
		if err := st.x.install(runCtx, wr); err != nil {
			return finish(err)
		}
	} else if err := st.installMercury(runCtx, wr); err != nil {
		return finish(err)
	}
	if _, err := wasi_snapshot_preview1.Instantiate(runCtx, wr); err != nil {
		return finish(err)
	}
	mc := wazero.NewModuleConfig().WithName("").WithStdout(logs).WithStderr(logs).WithStartFunctions()
	mod, err := wr.InstantiateModule(runCtx, compiled, mc)
	if err != nil {
		return finish(err)
	}
	if init := mod.ExportedFunction("_initialize"); init != nil {
		if _, err := init.Call(runCtx); err != nil {
			return finish(err)
		}
	}
	fn := mod.ExportedFunction(export)
	if fn == nil {
		return finish(&Failure{Code: "plugin_no_export", Detail: "the plugin does not export " + r.export})
	}
	vals, err := fn.Call(runCtx)
	if err != nil {
		return finish(err)
	}
	if st.outOver {
		return finish(&Failure{Code: "plugin_output", Detail: "the plugin's result is larger than 4 MB"})
	}
	if res.extism {
		res.toolErr = st.x.outcome(vals)
		return finish(nil)
	}
	if len(vals) > 0 && api.DecodeI32(vals[0]) != 0 {
		msg := strings.TrimSpace(st.out.String())
		if len(msg) > 500 {
			msg = msg[:500]
		}
		return finish(&Failure{Code: "plugin_failed", Detail: crashDetail(res.logs, fmt.Sprintf("%s returned code %d %s", r.export, api.DecodeI32(vals[0]), msg))})
	}
	return finish(nil)
}

// installMercury adds the host functions of Mercury's own ABI.
func (h *hostState) installMercury(ctx context.Context, wr wazero.Runtime) error {
	_, err := wr.NewHostModuleBuilder("mercury").
		NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(h.inputLen), nil, []api.ValueType{api.ValueTypeI32}).Export("input_len").
		NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(h.inputRead), []api.ValueType{api.ValueTypeI32, api.ValueTypeI32}, []api.ValueType{api.ValueTypeI32}).Export("input_read").
		NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(h.outputWrite), []api.ValueType{api.ValueTypeI32, api.ValueTypeI32}, nil).Export("output_write").
		NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(h.log), []api.ValueType{api.ValueTypeI32, api.ValueTypeI32, api.ValueTypeI32}, nil).Export("log").
		NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(h.httpRequest), []api.ValueType{api.ValueTypeI32, api.ValueTypeI32}, []api.ValueType{api.ValueTypeI32}).Export("http_request").
		NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(h.httpResponseRead), []api.ValueType{api.ValueTypeI32, api.ValueTypeI32}, []api.ValueType{api.ValueTypeI32}).Export("http_response_read").
		Instantiate(ctx)
	return err
}

func crashDetail(logs, msg string) string {
	logs = strings.TrimSpace(logs)
	if logs == "" {
		return msg
	}
	if len(logs) > 600 {
		logs = logs[len(logs)-600:]
	}
	return msg + "; log: " + logs
}

func firstLineOf(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

// ---- host functions ----

func (h *hostState) inputLen(_ context.Context, _ api.Module, stack []uint64) {
	stack[0] = api.EncodeI32(int32(len(h.run.input))) //nolint:gosec // lengths here are bounded far below 2^31 by the plugin I/O limits
}

// inputRead(ptr, n) copies up to n bytes of the input to the plugin's memory
// and returns how many.
func (h *hostState) inputRead(_ context.Context, m api.Module, stack []uint64) {
	ptr, n := api.DecodeU32(stack[0]), int(api.DecodeI32(stack[1]))
	if n > len(h.run.input) {
		n = len(h.run.input)
	}
	if n < 0 || !m.Memory().Write(ptr, h.run.input[:n]) {
		stack[0] = api.EncodeI32(-1)
		return
	}
	stack[0] = api.EncodeI32(int32(n)) //nolint:gosec // lengths here are bounded far below 2^31 by the plugin I/O limits
}

func (h *hostState) outputWrite(_ context.Context, m api.Module, stack []uint64) {
	ptr, n := api.DecodeU32(stack[0]), api.DecodeU32(stack[1])
	b, ok := m.Memory().Read(ptr, n)
	if !ok {
		return
	}
	if h.out.Len()+len(b) > pluginMaxOutput {
		h.outOver = true
		return
	}
	h.out.Write(b)
}

var logLevels = []string{"debug", "info", "warn", "error"}

func (h *hostState) log(_ context.Context, m api.Module, stack []uint64) {
	level, ptr, n := int(api.DecodeI32(stack[0])), api.DecodeU32(stack[1]), api.DecodeU32(stack[2])
	b, ok := m.Memory().Read(ptr, n)
	if !ok {
		return
	}
	if level < 0 || level >= len(logLevels) {
		level = 1
	}
	_, _ = fmt.Fprintf(h.logs, "[%s] %s\n", logLevels[level], b)
}

type pluginHTTPRequest struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
	// BodyBase64 sends binary data instead of Body.
	BodyBase64 string `json:"body_base64"`
}

type pluginHTTPResponse struct {
	Status     int               `json:"status,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	Body       string            `json:"body,omitempty"`
	BodyBase64 string            `json:"body_base64,omitempty"`
	Truncated  bool              `json:"truncated,omitempty"`
	Error      string            `json:"error,omitempty"`
}

// httpRequest(ptr, n) sends the JSON request at ptr, keeps the JSON answer and
// returns its length; http_response_read copies it out.
func (h *hostState) httpRequest(_ context.Context, m api.Module, stack []uint64) {
	ptr, n := api.DecodeU32(stack[0]), api.DecodeU32(stack[1])
	var resp pluginHTTPResponse
	if b, ok := m.Memory().Read(ptr, n); !ok {
		resp.Error = "bad memory range"
	} else {
		resp = h.doHTTP(b)
	}
	h.resp, _ = json.Marshal(resp)
	stack[0] = api.EncodeI32(int32(len(h.resp))) //nolint:gosec // lengths here are bounded far below 2^31 by the plugin I/O limits
}

func (h *hostState) httpResponseRead(_ context.Context, m api.Module, stack []uint64) {
	ptr, n := api.DecodeU32(stack[0]), int(api.DecodeI32(stack[1]))
	if n > len(h.resp) {
		n = len(h.resp)
	}
	if n < 0 || !m.Memory().Write(ptr, h.resp[:n]) {
		stack[0] = api.EncodeI32(-1)
		return
	}
	stack[0] = api.EncodeI32(int32(n)) //nolint:gosec // lengths here are bounded far below 2^31 by the plugin I/O limits
}

func (h *hostState) doHTTP(raw []byte) pluginHTTPResponse {
	var in pluginHTTPRequest
	if err := json.Unmarshal(raw, &in); err != nil {
		h.requests++
		return pluginHTTPResponse{Error: "the request is not valid JSON"}
	}
	var body []byte
	switch {
	case in.BodyBase64 != "":
		b, err := base64.StdEncoding.DecodeString(in.BodyBase64)
		if err != nil || len(b) > pluginMaxReqBody {
			h.requests++
			return pluginHTTPResponse{Error: "the request body is not valid base64 or is larger than 1 MB"}
		}
		body = b
	case in.Body != "":
		if len(in.Body) > pluginMaxReqBody {
			h.requests++
			return pluginHTTPResponse{Error: "the request body is larger than 1 MB"}
		}
		body = []byte(in.Body)
	}
	f := h.fetch(in, body)
	if f.err != "" {
		return pluginHTTPResponse{Error: f.err}
	}
	out := pluginHTTPResponse{Status: f.status, Headers: f.headers, Truncated: f.truncated}
	if utf8.Valid(f.body) {
		out.Body = string(f.body)
	} else {
		out.BodyBase64 = base64.StdEncoding.EncodeToString(f.body)
	}
	return out
}

// pluginFetched is the outcome of one allowed HTTP request.
type pluginFetched struct {
	status    int
	headers   map[string]string
	body      []byte
	truncated bool
	err       string
}

// fetch sends a request on a plugin's behalf: only to the manifest's hosts
// (also across redirects), through the egress client, with capped counts and
// sizes. Both ABIs go through here.
func (h *hostState) fetch(in pluginHTTPRequest, body []byte) pluginFetched {
	h.requests++
	if h.requests > pluginMaxRequests {
		return pluginFetched{err: fmt.Sprintf("more than %d HTTP requests in one call", pluginMaxRequests)}
	}
	u, err := url.Parse(in.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return pluginFetched{err: "use an http or https address"}
	}
	if !hostMatch(h.run.hosts, u.Hostname()) {
		return pluginFetched{err: "the host " + u.Hostname() + " is not in the plugin's allowed hosts"}
	}
	method := strings.ToUpper(strings.TrimSpace(in.Method))
	if method == "" {
		method = http.MethodGet
	}
	if !contains([]string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"}, method) {
		return pluginFetched{err: "unsupported method " + method}
	}
	var rdr io.Reader
	if len(body) > 0 {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(h.ctx, method, u.String(), rdr)
	if err != nil {
		return pluginFetched{err: "bad request"}
	}
	for k, v := range in.Headers {
		if strings.EqualFold(k, "host") || strings.EqualFold(k, "content-length") || strings.ContainsAny(k+v, "\r\n") {
			continue
		}
		req.Header.Set(k, v)
	}
	req.Header.Set("User-Agent", "Mercury-Plugin")
	// A redirect may not leave the allowed hosts either.
	cc := *h.run.client
	inner := cc.CheckRedirect
	cc.CheckRedirect = func(rq *http.Request, via []*http.Request) error {
		if !hostMatch(h.run.hosts, rq.URL.Hostname()) {
			return fmt.Errorf("redirect to %s, which is not in the plugin's allowed hosts", rq.URL.Hostname())
		}
		if inner != nil {
			return inner(rq, via)
		}
		return nil
	}
	resp, err := cc.Do(req)
	if err != nil {
		return pluginFetched{err: pluginNetError(err)}
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, pluginMaxRespBody+1))
	if err != nil && h.ctx.Err() != nil {
		return pluginFetched{err: "the request did not finish in time"}
	}
	out := pluginFetched{status: resp.StatusCode, headers: map[string]string{}}
	if len(data) > pluginMaxRespBody {
		data, out.truncated = data[:pluginMaxRespBody], true
	}
	out.body = data
	for k := range resp.Header {
		out.headers[strings.ToLower(k)] = resp.Header.Get(k)
	}
	return out
}

func pluginNetError(err error) string {
	switch {
	case egress.IsBlocked(err):
		return "the address is in a private network and is not allowed"
	case errors.Is(err, context.DeadlineExceeded):
		return "the request did not finish in time"
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return scrubText(ue.Err.Error(), "")
	}
	return scrubText(err.Error(), "")
}
