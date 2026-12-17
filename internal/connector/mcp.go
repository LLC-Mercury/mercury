package connector

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// MCP client: the streamable HTTP transport, with a fallback to the older
// HTTP+SSE transport that many servers still speak. Sessions are kept per
// connector and reused between agent runs, closed after a while unused.

const (
	mcpProtocol = "2025-06-18"
	mcpIdle     = 10 * time.Minute
	// mcpStreamIdle ends a legacy event stream that sends nothing at all; the
	// next request opens it again.
	mcpStreamIdle = 5 * time.Minute
	mcpMaxTools   = 200
)

var (
	errSessionGone = errors.New("mcp: session expired")
	errNoStream    = errors.New("mcp: server does not speak streamable HTTP")
	// errTokenRejected is a 401 for a request that carried an OAuth token.
	errTokenRejected = errors.New("mcp: token rejected")
)

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("%s (code %d)", e.Message, e.Code) }

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func (m *rpcMessage) idIs(id int64) bool {
	return strings.TrimSpace(string(m.ID)) == fmt.Sprint(id)
}

type mcpPool struct {
	mu      sync.Mutex
	clients map[string]*mcpClient
}

func newMCPPool() *mcpPool { return &mcpPool{clients: map[string]*mcpClient{}} }

func (p *mcpPool) client(c *Connector, hc *http.Client, tok tokenSource) *mcpClient {
	secret := c.secret
	if tok != nil {
		secret = "" // the token set changes with every refresh; the client asks for it each time
	}
	sum := sha256.Sum256([]byte(c.Config.URL + "\x00" + c.Config.Auth + "\x00" + c.Config.AuthName + "\x00" + c.Config.Username + "\x00" + secret))
	fp := hex.EncodeToString(sum[:])
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for id, cl := range p.clients {
		if now.Sub(cl.used()) > mcpIdle {
			go cl.close()
			delete(p.clients, id)
		}
	}
	if cl, ok := p.clients[c.ID]; ok && cl.fingerprint == fp {
		cl.touch()
		return cl
	} else if ok {
		go cl.close()
	}
	conn := *c // the client keeps its own copy of the address and secret
	cl := &mcpClient{url: c.Config.URL, http: hc, fingerprint: fp, auth: conn.authorize, tok: tok}
	cl.touch()
	if c.ID != "" {
		p.clients[c.ID] = cl
	}
	return cl
}

func (p *mcpPool) drop(id string) {
	p.mu.Lock()
	cl := p.clients[id]
	delete(p.clients, id)
	p.mu.Unlock()
	if cl != nil {
		go cl.close()
	}
}

func (p *mcpPool) closeAll() {
	p.mu.Lock()
	list := p.clients
	p.clients = map[string]*mcpClient{}
	p.mu.Unlock()
	for _, cl := range list {
		cl.close()
	}
}

// tokenSource gives an OAuth connector's access token; rejected is the token
// the server just refused (empty on the first try).
type tokenSource func(ctx context.Context, rejected string) (string, error)

// rpcCaller is an open MCP session of either transport.
type rpcCaller interface {
	request(ctx context.Context, method string, params any) (json.RawMessage, error)
}

// caller returns the session of a connector: a process for mcp-stdio, a
// remote client for mcp.
func (s *Service) caller(c *Connector) rpcCaller {
	if c.Kind == KindMCPStdio {
		return stdioCaller{pool: s.stdio, conn: c}
	}
	return s.mcp.client(c, s.clientFor(c), s.tokenFunc(c))
}

type mcpClient struct {
	url         string
	http        *http.Client
	auth        func(*http.Request)
	tok         tokenSource // OAuth: the access token, refreshed as needed
	fingerprint string
	ids         atomic.Int64
	lastUsed    atomic.Int64

	mu       sync.Mutex
	ready    bool
	session  string
	protocol string
	legacy   *legacyStream
}

func (c *mcpClient) touch()          { c.lastUsed.Store(time.Now().UnixMilli()) }
func (c *mcpClient) used() time.Time { return time.UnixMilli(c.lastUsed.Load()) }

func (c *mcpClient) close() {
	c.mu.Lock()
	session, legacy := c.session, c.legacy
	c.ready, c.session, c.legacy = false, "", nil
	c.mu.Unlock()
	if legacy != nil {
		legacy.close()
	}
	if session != "" {
		// Tell the server it can forget the session; failures do not matter.
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.url, nil); err == nil {
			req.Header.Set("Mcp-Session-Id", session)
			if _, err := c.sign(ctx, req); err == nil {
				if resp, err := c.http.Do(req); err == nil {
					_ = resp.Body.Close()
				}
			}
		}
	}
}

// request sends one JSON-RPC request, starting or renewing the session as needed.
func (c *mcpClient) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.touch()
	if err := c.ensure(ctx); err != nil {
		return nil, err
	}
	res, err := c.send(ctx, method, params)
	if errors.Is(err, errSessionGone) {
		c.mu.Lock()
		c.ready, c.session = false, ""
		c.mu.Unlock()
		if err := c.ensure(ctx); err != nil {
			return nil, err
		}
		res, err = c.send(ctx, method, params)
	}
	return res, err
}

func (c *mcpClient) ensure(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ready {
		return nil
	}
	init := map[string]any{
		"protocolVersion": mcpProtocol,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]string{"name": "Mercury", "version": "0.1"},
	}
	id := c.ids.Add(1)
	res, err := c.post(ctx, rpc(id, "initialize", init), id, true, "", "")
	if errors.Is(err, errNoStream) {
		// An older server: open its event stream and talk through the endpoint it names.
		ls, lerr := openLegacy(ctx, c)
		if lerr != nil {
			return lerr
		}
		c.legacy = ls
		id = c.ids.Add(1)
		res, err = ls.call(ctx, rpc(id, "initialize", init), id)
	}
	if err != nil {
		return err
	}
	var info struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(res, &info)
	c.protocol = info.ProtocolVersion
	note := map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}
	if c.legacy != nil {
		err = c.legacy.post(ctx, note)
	} else {
		_, err = c.post(ctx, note, 0, false, c.session, c.protocol)
	}
	if err != nil {
		return err
	}
	c.ready = true
	return nil
}

func rpc(id int64, method string, params any) map[string]any {
	m := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		m["params"] = params
	}
	return m
}

func (c *mcpClient) send(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.ids.Add(1)
	c.mu.Lock()
	legacy, session, protocol := c.legacy, c.session, c.protocol
	c.mu.Unlock()
	if legacy != nil {
		return legacy.call(ctx, rpc(id, method, params), id)
	}
	return c.post(ctx, rpc(id, method, params), id, false, session, protocol)
}

// post sends a message over streamable HTTP. The answer comes back either as
// JSON or as an event stream that ends with the response; wantID 0 means a
// notification, which gets no answer.
// The caller passes the session and protocol it saw, so post never reads
// fields another request may be changing; initializing stores the new session
// and is only called with c.mu held.
func (c *mcpClient) post(ctx context.Context, msg any, wantID int64, initializing bool, session, protocol string) (json.RawMessage, error) {
	res, tok, err := c.postOnce(ctx, msg, wantID, initializing, session, protocol)
	if errors.Is(err, errTokenRejected) {
		// The token was refused: get a new one once and try again.
		if _, terr := c.tok(ctx, tok); terr != nil {
			return nil, terr
		}
		res, _, err = c.postOnce(ctx, msg, wantID, initializing, session, protocol)
		if errors.Is(err, errTokenRejected) {
			return nil, signInFailure()
		}
	}
	return res, err
}

// sign adds the connector's credentials to a request and returns the OAuth
// token it used (empty for other kinds of sign-in).
func (c *mcpClient) sign(ctx context.Context, req *http.Request) (string, error) {
	if c.tok == nil {
		c.auth(req)
		return "", nil
	}
	t, err := c.tok(ctx, "")
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+t)
	return t, nil
}

func (c *mcpClient) postOnce(ctx context.Context, msg any, wantID int64, initializing bool, session, protocol string) (json.RawMessage, string, error) {
	var used string
	res, err := c.postReq(ctx, msg, wantID, initializing, session, protocol, &used)
	return res, used, err
}

func (c *mcpClient) postReq(ctx context.Context, msg any, wantID int64, initializing bool, session, protocol string, used *string) (json.RawMessage, error) {
	body, _ := json.Marshal(msg)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("User-Agent", "Mercury")
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	if protocol != "" {
		req.Header.Set("MCP-Protocol-Version", protocol)
	}
	t, err := c.sign(ctx, req)
	if err != nil {
		return nil, err
	}
	*used = t
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, reachFailure(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized && c.tok != nil {
		return nil, errTokenRejected
	}
	if initializing {
		c.session = resp.Header.Get("Mcp-Session-Id")
	}
	switch {
	case resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent:
		return nil, nil
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		f := &Failure{Code: "auth_failed", Detail: strings.TrimSpace(string(detail))}
		if strings.Contains(strings.ToLower(resp.Header.Get("WWW-Authenticate")), "resource_metadata") || f.Detail == "" {
			f.Detail = "the server asks to sign in; enter a token for it"
		}
		return nil, f
	case resp.StatusCode == http.StatusNotFound && !initializing && session != "":
		return nil, errSessionGone
	case initializing && (resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotFound ||
		resp.StatusCode == http.StatusBadRequest):
		return nil, errNoStream
	case resp.StatusCode >= 300:
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, httpFailure(resp.StatusCode, detail)
	}
	if wantID == 0 {
		return nil, nil
	}
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if ct == "text/event-stream" {
		var out json.RawMessage
		var outErr error
		found := false
		err := readEvents(resp.Body, func(_, data string) bool {
			var m rpcMessage
			if json.Unmarshal([]byte(data), &m) != nil {
				return false
			}
			if m.Method != "" && len(m.ID) > 0 {
				c.answerServer(ctx, &m, nil, session, protocol)
				return false
			}
			if m.idIs(wantID) {
				found = true
				out, outErr = m.Result, nil
				if m.Error != nil {
					outErr = m.Error
				}
				return true
			}
			return false
		})
		if !found {
			if err == nil {
				err = io.ErrUnexpectedEOF
			}
			if initializing {
				return nil, &Failure{Code: "not_mcp", Detail: "the server closed the stream without answering"}
			}
			return nil, reachFailure(err)
		}
		return out, outErr
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return nil, reachFailure(err)
	}
	var msgs []rpcMessage
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
		_ = json.Unmarshal(raw, &msgs)
	} else {
		var m rpcMessage
		if json.Unmarshal(raw, &m) == nil {
			msgs = []rpcMessage{m}
		}
	}
	for _, m := range msgs {
		if m.idIs(wantID) {
			if m.Error != nil {
				return nil, m.Error
			}
			return m.Result, nil
		}
	}
	if initializing {
		return nil, &Failure{Code: "not_mcp", Detail: "the address does not answer like an MCP server"}
	}
	return nil, &Failure{Code: "server_error", Detail: "the server sent no answer"}
}

// answerServer replies to a request the server makes of us: ping is
// answered; sampling, elicitation and the rest are declined.
func (c *mcpClient) answerServer(ctx context.Context, m *rpcMessage, legacy *legacyStream, session, protocol string) {
	reply := map[string]any{"jsonrpc": "2.0", "id": m.ID}
	if m.Method == "ping" {
		reply["result"] = map[string]any{}
	} else {
		reply["error"] = map[string]any{"code": -32601, "message": "Mercury does not support " + m.Method}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if legacy != nil {
		_ = legacy.post(ctx, reply)
		return
	}
	_, _ = c.post(ctx, reply, 0, false, session, protocol)
}

// legacyStream is the HTTP+SSE transport: one long GET carries every answer,
// requests go by POST to the endpoint the server announced.
type legacyStream struct {
	client   *mcpClient
	endpoint string
	cancel   context.CancelFunc
	done     chan struct{}

	mu      sync.Mutex
	waiters map[string]chan rpcMessage
	err     error
}

func openLegacy(ctx context.Context, c *mcpClient) (*legacyStream, error) {
	streamCtx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, c.url, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("User-Agent", "Mercury")
	if _, err := c.sign(ctx, req); err != nil {
		cancel()
		return nil, err
	}
	resp, err := c.http.Do(req) //nolint:bodyclose // the stream goroutine below closes the body
	if err != nil {
		cancel()
		return nil, reachFailure(err)
	}
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		_ = resp.Body.Close()
		cancel()
		return nil, &Failure{Code: "auth_failed", Detail: "the server asks to sign in; enter a token for it"}
	}
	if resp.StatusCode != http.StatusOK || ct != "text/event-stream" {
		_ = resp.Body.Close()
		cancel()
		return nil, &Failure{Code: "not_mcp", Detail: "the address does not answer like an MCP server"}
	}
	ls := &legacyStream{client: c, cancel: cancel, done: make(chan struct{}), waiters: map[string]chan rpcMessage{}}
	endpoint := make(chan string, 1)
	go func() {
		defer close(ls.done)
		defer func() { _ = resp.Body.Close() }()
		idle := time.AfterFunc(mcpStreamIdle, cancel)
		defer idle.Stop()
		err := readEvents(&idleReader{resp.Body, idle, mcpStreamIdle}, func(event, data string) bool {
			if event == "endpoint" {
				select {
				case endpoint <- strings.TrimSpace(data):
				default:
				}
				return false
			}
			var m rpcMessage
			if json.Unmarshal([]byte(data), &m) != nil {
				return false
			}
			if m.Method != "" && len(m.ID) > 0 {
				go c.answerServer(streamCtx, &m, ls, "", "")
				return false
			}
			ls.mu.Lock()
			w := ls.waiters[strings.TrimSpace(string(m.ID))]
			ls.mu.Unlock()
			if w != nil {
				w <- m
			}
			return false
		})
		ls.mu.Lock()
		ls.err = err
		if ls.err == nil {
			ls.err = io.EOF
		}
		ls.mu.Unlock()
	}()
	select {
	case ep := <-endpoint:
		base, _ := url.Parse(c.url)
		ref, err := url.Parse(ep)
		if err != nil {
			ls.close()
			return nil, &Failure{Code: "not_mcp", Detail: "the server announced a bad endpoint"}
		}
		ls.endpoint = base.ResolveReference(ref).String()
		return ls, nil
	case <-ls.done:
		return nil, &Failure{Code: "not_mcp", Detail: "the server closed the stream before naming its endpoint"}
	case <-ctx.Done():
		ls.close()
		return nil, reachFailure(ctx.Err())
	}
}

func (ls *legacyStream) close() {
	ls.cancel()
}

func (ls *legacyStream) post(ctx context.Context, msg any) error {
	body, _ := json.Marshal(msg)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ls.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if _, err := ls.client.sign(ctx, req); err != nil {
		return err
	}
	resp, err := ls.client.http.Do(req)
	if err != nil {
		return reachFailure(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return httpFailure(resp.StatusCode, detail)
	}
	return nil
}

func (ls *legacyStream) call(ctx context.Context, msg any, id int64) (json.RawMessage, error) {
	key := fmt.Sprint(id)
	w := make(chan rpcMessage, 1)
	ls.mu.Lock()
	if ls.err != nil {
		ls.mu.Unlock()
		return nil, errSessionGone
	}
	ls.waiters[key] = w
	ls.mu.Unlock()
	defer func() {
		ls.mu.Lock()
		delete(ls.waiters, key)
		ls.mu.Unlock()
	}()
	if err := ls.post(ctx, msg); err != nil {
		return nil, err
	}
	select {
	case m := <-w:
		if m.Error != nil {
			return nil, m.Error
		}
		return m.Result, nil
	case <-ls.done:
		return nil, errSessionGone
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

var errEventTooLarge = errors.New("the server sent an oversized stream event")

// idleReader cancels a stream that stays silent for d.
type idleReader struct {
	r io.Reader
	t *time.Timer
	d time.Duration
}

func (i *idleReader) Read(p []byte) (int, error) {
	n, err := i.r.Read(p)
	if n > 0 {
		i.t.Reset(i.d)
	}
	return n, err
}

// readEvents reads a server-sent event stream until fn returns true. One
// event may carry at most maxResponse bytes of data.
func readEvents(r io.Reader, fn func(event, data string) bool) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxResponse)
	var event string
	var data strings.Builder
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if data.Len() > 0 {
				if fn(event, data.String()) {
					return nil
				}
			}
			event = ""
			data.Reset()
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(line[6:])
		case strings.HasPrefix(line, "data:"):
			if data.Len()+len(line) > maxResponse {
				return errEventTooLarge
			}
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(line[5:], " "))
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if data.Len() > 0 {
		fn(event, data.String())
	}
	return nil
}

// mcpTools connects to the server and lists its tools.
func (s *Service) mcpTools(ctx context.Context, c *Connector) ([]Tool, error) {
	cl := s.caller(c)
	var tools []Tool
	cursor := ""
	for len(tools) < mcpMaxTools {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		res, err := cl.request(ctx, "tools/list", params)
		if err != nil {
			var re *rpcError
			if errors.As(err, &re) {
				return nil, &Failure{Code: "server_error", Detail: re.Message}
			}
			return nil, err
		}
		var page struct {
			Tools []struct {
				Name        string          `json:"name"`
				Title       string          `json:"title"`
				Description string          `json:"description"`
				InputSchema json.RawMessage `json:"inputSchema"`
				Annotations struct {
					Title        string `json:"title"`
					ReadOnlyHint bool   `json:"readOnlyHint"`
				} `json:"annotations"`
			} `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(res, &page); err != nil {
			return nil, &Failure{Code: "not_mcp", Detail: "the tool list is not in MCP format"}
		}
		for _, t := range page.Tools {
			if t.Name == "" {
				continue
			}
			title := t.Title
			if title == "" {
				title = t.Annotations.Title
			}
			schema := t.InputSchema
			if len(schema) == 0 || string(schema) == "null" {
				schema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			tools = append(tools, Tool{Name: t.Name, Title: short(title, 120), Description: short(t.Description, descriptionN),
				Schema: schema, ReadOnly: t.Annotations.ReadOnlyHint})
		}
		if page.NextCursor == "" || len(page.Tools) == 0 {
			break
		}
		cursor = page.NextCursor
	}
	return tools, nil
}

// callMCP runs a tool on the server and flattens its content to text.
func (s *Service) callMCP(ctx context.Context, c *Connector, name string, args json.RawMessage) (Output, error) {
	cl := s.caller(c)
	res, err := cl.request(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		var re *rpcError
		if errors.As(err, &re) {
			return Output{Text: re.Message, IsError: true}, nil
		}
		return Output{}, err
	}
	var out struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			MimeType string `json:"mimeType"`
			URI      string `json:"uri"`
			Name     string `json:"name"`
			Resource struct {
				URI  string `json:"uri"`
				Text string `json:"text"`
			} `json:"resource"`
		} `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
		IsError    bool            `json:"isError"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return Output{Text: string(res)}, nil
	}
	var parts []string
	for _, p := range out.Content {
		switch p.Type {
		case "text":
			parts = append(parts, p.Text)
		case "image", "audio":
			parts = append(parts, "["+p.Type+" "+p.MimeType+"]")
		case "resource_link":
			parts = append(parts, "[link "+p.Name+" "+p.URI+"]")
		case "resource":
			if p.Resource.Text != "" {
				parts = append(parts, p.Resource.Text)
			} else {
				parts = append(parts, "[resource "+p.Resource.URI+"]")
			}
		}
	}
	text := strings.Join(parts, "\n")
	if text == "" && len(out.Structured) > 0 {
		text = string(out.Structured)
	}
	return Output{Text: text, IsError: out.IsError}, nil
}
