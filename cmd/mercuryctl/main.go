// Command mercuryctl calls a published Mercury assistant or flow from the
// terminal through the Service API. The key decides what is called: an
// assistant key (mk-…) or a flow key (mf-…).
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"time"
)

// version is set at build time: -ldflags "-X main.version=v0.1.0".
var version = "dev"

const (
	exitOK    = 0
	exitAPI   = 1 // the server answered with an error, the run failed or was stopped
	exitUsage = 2
)

const usageText = `mercuryctl calls a published Mercury assistant (mk- key) or flow (mf- key).

Usage:
  mercuryctl [-url URL] [-key KEY] <command> [flags] [arguments]

Commands:
  chat [-c conversation] [-user id] [-i name=value]... "question"
        Ask an assistant (mk- key) or a chat flow (mf- key); the answer streams to stdout.
        The conversation ID is printed to stderr: pass it with -c to continue.
  run [-i name=value]... [-q query] [-c conversation] [-user id] [-json]
        Run a flow (mf- key). Node progress goes to stderr; answer text and
        outputs to stdout. -json prints the whole result as JSON instead.
        -i name:=JSON sends a JSON value (number, list, object) instead of text.
  version
        Print the version.
` + pluginUsage + `
Configuration:
  -url  server address   (or MERCURY_URL), e.g. http://localhost:8080
  -key  API key          (or MERCURY_KEY); for plugin debug a debug key (or MERCURY_DEBUG_KEY)

Ctrl+C stops the answer or the run on the server.
Exit codes: 0 ok (or the run waits for a person), 1 API error or failed run, 2 usage error.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

// inputList collects repeated -i name=value flags.
type inputList []string

func (l *inputList) String() string     { return strings.Join(*l, ",") }
func (l *inputList) Set(v string) error { *l = append(*l, v); return nil }

type options struct {
	url, key    string
	user, conv  string
	query       string
	inputs      inputList
	json        bool
	positionals []string
	command     string
	rest        []string // the arguments after the command, for commands with their own flags
}

type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

// parseFlags parses flags that may come before or after positional arguments.
func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		rest := fs.Args()
		if len(args) > len(rest) && args[len(args)-len(rest)-1] == "--" {
			return append(pos, rest...), nil // everything after "--" is positional
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

// parseArgs reads the command line and the environment.
func parseArgs(args []string, getenv func(string) string) (*options, error) {
	o := &options{}
	global := flag.NewFlagSet("mercuryctl", flag.ContinueOnError)
	global.SetOutput(io.Discard)
	global.StringVar(&o.url, "url", "", "server address")
	global.StringVar(&o.key, "key", "", "API key")
	if err := global.Parse(args); err != nil {
		return nil, &usageError{err.Error()}
	}
	rest := global.Args()
	if len(rest) == 0 {
		return nil, &usageError{"no command"}
	}
	o.command = rest[0]
	o.rest = rest[1:]
	switch o.command {
	case "version":
		return o, nil
	case "plugin":
		return o, nil // parsed by parsePluginArgs, which has its own flags and key kind
	case "chat", "run":
	default:
		return nil, &usageError{fmt.Sprintf("unknown command %q", o.command)}
	}
	fs := flag.NewFlagSet(o.command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.url, "url", o.url, "server address")
	fs.StringVar(&o.key, "key", o.key, "API key")
	fs.StringVar(&o.conv, "c", "", "conversation ID to continue")
	fs.StringVar(&o.user, "user", "cli", "end user ID")
	fs.Var(&o.inputs, "i", "input name=value (repeatable)")
	if o.command == "run" {
		fs.StringVar(&o.query, "q", "", "query (chat flows)")
		fs.BoolVar(&o.json, "json", false, "print the result as JSON")
	}
	pos, err := parseFlags(fs, rest[1:])
	if err != nil {
		return nil, &usageError{err.Error()}
	}
	o.positionals = pos
	if o.url == "" {
		o.url = getenv("MERCURY_URL")
	}
	if o.key == "" {
		o.key = getenv("MERCURY_KEY")
	}
	o.url = strings.TrimRight(strings.TrimSpace(o.url), "/")
	o.key = strings.TrimSpace(o.key)
	switch {
	case o.url == "":
		return nil, &usageError{"no server address: pass -url or set MERCURY_URL"}
	case !strings.HasPrefix(o.url, "http://") && !strings.HasPrefix(o.url, "https://"):
		return nil, &usageError{"the server address must start with http:// or https://"}
	case o.key == "":
		return nil, &usageError{"no API key: pass -key or set MERCURY_KEY"}
	case !strings.HasPrefix(o.key, "mk-") && !strings.HasPrefix(o.key, "mf-"):
		return nil, &usageError{"the API key must start with mk- (assistant) or mf- (flow)"}
	}
	switch o.command {
	case "chat":
		if len(o.positionals) != 1 || strings.TrimSpace(o.positionals[0]) == "" {
			return nil, &usageError{`chat takes one question, e.g. mercuryctl chat "Hello"`}
		}
		o.query = o.positionals[0]
	case "run":
		if strings.HasPrefix(o.key, "mk-") {
			return nil, &usageError{"run needs a flow key (mf-); for an assistant use chat"}
		}
		if len(o.positionals) > 0 {
			return nil, &usageError{fmt.Sprintf("run takes no arguments (got %q); pass inputs with -i name=value", o.positionals[0])}
		}
	}
	return o, nil
}

// parseInputs turns name=value (text) and name:=JSON pairs into a map.
func parseInputs(list []string, allowJSON bool) (map[string]any, error) {
	if len(list) == 0 {
		return nil, nil
	}
	out := make(map[string]any, len(list))
	for _, kv := range list {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || name == "" || name == ":" {
			return nil, &usageError{fmt.Sprintf("bad input %q: use name=value", kv)}
		}
		if n, isJSON := strings.CutSuffix(name, ":"); isJSON {
			if !allowJSON {
				return nil, &usageError{fmt.Sprintf("bad input %q: an assistant takes text values only", kv)}
			}
			var v any
			if err := json.Unmarshal([]byte(value), &v); err != nil {
				return nil, &usageError{fmt.Sprintf("bad input %q: not JSON: %v", kv, err)}
			}
			out[n] = v
			continue
		}
		out[name] = value
	}
	return out, nil
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help" || args[0] == "help") {
		_, _ = fmt.Fprint(stdout, usageText)
		return exitOK
	}
	o, err := parseArgs(args, getenv)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "mercuryctl: %v\n\n%s", err, usageText)
		return exitUsage
	}
	if o.command == "version" {
		_, _ = fmt.Fprintf(stdout, "mercuryctl %s\n", version)
		return exitOK
	}
	if o.command == "plugin" {
		po, err := parsePluginArgs(o.rest, getenv, o)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "mercuryctl: %v\n\n%s", err, usageText)
			return exitUsage
		}
		return runPluginDebug(ctx, po, stdout, stderr)
	}
	inputs, err := parseInputs(o.inputs, strings.HasPrefix(o.key, "mf-"))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "mercuryctl: %v\n", err)
		return exitUsage
	}
	c := &client{base: o.url, key: o.key, http: &http.Client{}}
	if strings.HasPrefix(o.key, "mk-") {
		return chatAssistant(ctx, c, o, inputs, stdout, stderr)
	}
	return runFlow(ctx, c, o, inputs, stdout, stderr)
}

// ---- HTTP ----

type client struct {
	base, key string
	http      *http.Client
}

// apiError is an error answer of the server: {"error": {"code", "message", "field"}}.
type apiError struct {
	Status     int
	Code       string `json:"code"`
	Message    string `json:"message"`
	Field      string `json:"field"`
	RetryAfter string
}

func (e *apiError) Error() string {
	s := fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Message)
	if e.Field != "" {
		s += " (field " + e.Field + ")"
	}
	if e.RetryAfter != "" {
		s += "; retry after " + e.RetryAfter + " s"
	}
	return s
}

func (c *client) post(ctx context.Context, path string, body any, stream bool) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("User-Agent", "mercuryctl/"+version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var env struct {
		Error *apiError `json:"error"`
	}
	e := &apiError{}
	if json.Unmarshal(raw, &env) == nil && env.Error != nil && env.Error.Code != "" {
		e = env.Error
	} else {
		e.Code = fmt.Sprintf("http_%d", resp.StatusCode)
		e.Message = strings.TrimSpace(string(raw))
		if len(e.Message) > 200 {
			e.Message = e.Message[:200]
		}
		if e.Message == "" {
			e.Message = resp.Status
		}
	}
	e.Status = resp.StatusCode
	e.RetryAfter = resp.Header.Get("Retry-After")
	return nil, e
}

func (c *client) stopRun(ctx context.Context, runID string) error {
	resp, err := c.post(ctx, "/api/v1/service/flows/runs/"+runID+"/stop", nil, false)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

func reportErr(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintf(stderr, "mercuryctl: %v\n", err)
	return exitAPI
}

// lineTracker remembers whether the text on stdout ends mid-line.
type lineTracker struct {
	w    io.Writer
	open bool
}

func (t *lineTracker) write(s string) {
	if s == "" {
		return
	}
	_, _ = fmt.Fprint(t.w, s)
	t.open = !strings.HasSuffix(s, "\n")
}

func (t *lineTracker) endLine() {
	if t.open {
		_, _ = fmt.Fprintln(t.w)
		t.open = false
	}
}

// ---- assistant ----

func chatAssistant(ctx context.Context, c *client, o *options, inputs map[string]any, stdout, stderr io.Writer) int {
	body := map[string]any{"query": o.query, "user": o.user, "stream": true}
	if o.conv != "" {
		body["conversation_id"] = o.conv
	}
	if inputs != nil {
		body["inputs"] = inputs
	}
	// Ctrl+C cancels ctx, which closes the connection: the server stops
	// generating and keeps the partial answer.
	resp, err := c.post(ctx, "/api/v1/service/chat", body, true)
	if err != nil {
		if ctx.Err() != nil {
			_, _ = fmt.Fprintln(stderr, "mercuryctl: stopped")
		}
		return reportErr(stderr, err)
	}
	defer func() { _ = resp.Body.Close() }()
	out := &lineTracker{w: stdout}
	var convID, status string
	var failure *apiError
	ended := false
	err = readSSE(resp.Body, func(ev sseEvent) error {
		var d map[string]any
		if err := json.Unmarshal([]byte(ev.Data), &d); err != nil {
			return fmt.Errorf("bad %s event: %w", ev.Event, err)
		}
		switch ev.Event {
		case "start":
			convID, _ = d["conversation_id"].(string)
		case "message":
			s, _ := d["delta"].(string)
			out.write(s)
		case "step":
			kind, _ := d["kind"].(string)
			if kind == "thought" {
				out.endLine() // the text so far was the model thinking aloud
				return nil
			}
			title, _ := d["title"].(string)
			st, _ := d["status"].(string)
			out.endLine()
			_, _ = fmt.Fprintf(stderr, "[tool] %s: %s\n", title, st)
		case "message_end":
			status, _ = d["status"].(string)
			if id, _ := d["conversation_id"].(string); id != "" {
				convID = id
			}
			ended = true
		case "error":
			failure = &apiError{}
			failure.Code, _ = d["code"].(string)
			failure.Message, _ = d["message"].(string)
			ended = true
		}
		return nil
	})
	out.endLine()
	if convID != "" {
		_, _ = fmt.Fprintf(stderr, "conversation: %s\n", convID)
	}
	switch {
	case ctx.Err() != nil:
		_, _ = fmt.Fprintln(stderr, "mercuryctl: stopped")
		return exitAPI
	case failure != nil:
		_, _ = fmt.Fprintf(stderr, "mercuryctl: %s: %s\n", failure.Code, failure.Message)
		return exitAPI
	case err != nil:
		return reportErr(stderr, fmt.Errorf("the stream broke: %w", err))
	case !ended:
		return reportErr(stderr, errors.New("the stream ended before the answer finished"))
	case status != "done":
		_, _ = fmt.Fprintf(stderr, "mercuryctl: the answer ended with status %q\n", status)
		return exitAPI
	}
	return exitOK
}

// ---- flows ----

type nodeEvent struct {
	Title  string `json:"title"`
	Type   string `json:"node_type"`
	Parent string `json:"parent"`
	Status string `json:"status"`
	Error  string `json:"error"`
	MS     int64  `json:"ms"`
}

type runResult struct {
	RunID          string         `json:"run_id"`
	ConversationID string         `json:"conversation_id"`
	Status         string         `json:"status"`
	Outputs        map[string]any `json:"outputs"`
	Answer         string         `json:"answer"`
	Error          string         `json:"error"`
	ErrorCode      string         `json:"error_code"`
	ErrorNode      string         `json:"error_node"`
	// Waits is set when the run paused at a «wait for a person» step.
	Waits []struct {
		Title string `json:"title"`
		Link  string `json:"link"`
	} `json:"waits"`
}

// stopGrace is how long Ctrl+C waits for the server's final event after
// asking it to stop the run, before closing the connection.
var stopGrace = 3 * time.Second

func runFlow(ctx context.Context, c *client, o *options, inputs map[string]any, stdout, stderr io.Writer) int {
	chat := o.command == "chat"
	body := map[string]any{"stream": true}
	if inputs != nil {
		body["inputs"] = inputs
	}
	if o.query != "" {
		body["query"] = o.query
	}
	if o.conv != "" {
		body["conversation_id"] = o.conv
	}
	if o.user != "" {
		body["user"] = o.user
	}

	// The request outlives the first Ctrl+C: the run is stopped through the
	// API, and its final "stopped" event is still read.
	reqCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	var mu sync.Mutex
	runID := ""
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		select {
		case <-finished:
			return
		case <-ctx.Done():
		}
		mu.Lock()
		id := runID
		mu.Unlock()
		if id != "" {
			sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			if err := c.stopRun(sctx, id); err != nil {
				_, _ = fmt.Fprintf(stderr, "mercuryctl: stopping the run: %v\n", err)
			}
			scancel()
		}
		select {
		case <-finished:
		case <-time.After(stopGrace):
			cancel()
		}
	}()

	resp, err := c.post(reqCtx, "/api/v1/service/flows/run", body, true)
	if err != nil {
		return reportErr(stderr, err)
	}
	defer func() { _ = resp.Body.Close() }()
	out := &lineTracker{w: stdout}
	var result *runResult
	var rawResult json.RawMessage
	var failure *apiError
	err = readSSE(resp.Body, func(ev sseEvent) error {
		switch ev.Event {
		case "start":
			var d struct {
				RunID string `json:"run_id"`
			}
			if err := json.Unmarshal([]byte(ev.Data), &d); err != nil {
				return fmt.Errorf("bad start event: %w", err)
			}
			mu.Lock()
			runID = d.RunID
			mu.Unlock()
		case "node":
			var n nodeEvent
			if err := json.Unmarshal([]byte(ev.Data), &n); err != nil {
				return fmt.Errorf("bad node event: %w", err)
			}
			if chat && n.Status != "failed" {
				return nil
			}
			out.endLine()
			printNode(stderr, n)
		case "message":
			var d struct {
				Delta string `json:"delta"`
			}
			if err := json.Unmarshal([]byte(ev.Data), &d); err != nil {
				return fmt.Errorf("bad message event: %w", err)
			}
			if !o.json {
				out.write(d.Delta)
			}
		case "done":
			result = &runResult{}
			rawResult = json.RawMessage(ev.Data)
			if err := json.Unmarshal(rawResult, result); err != nil {
				return fmt.Errorf("bad done event: %w", err)
			}
		case "error":
			failure = &apiError{}
			if err := json.Unmarshal([]byte(ev.Data), failure); err != nil {
				return fmt.Errorf("bad error event: %w", err)
			}
		}
		return nil
	})
	out.endLine()
	switch {
	case failure != nil:
		_, _ = fmt.Fprintf(stderr, "mercuryctl: %s: %s\n", failure.Code, failure.Message)
		return exitAPI
	case result == nil && ctx.Err() != nil:
		_, _ = fmt.Fprintln(stderr, "mercuryctl: stopped")
		return exitAPI
	case result == nil && err != nil:
		return reportErr(stderr, fmt.Errorf("the stream broke: %w", err))
	case result == nil:
		return reportErr(stderr, errors.New("the stream ended before the run finished"))
	}

	if o.json {
		var buf bytes.Buffer
		if json.Indent(&buf, rawResult, "", "  ") == nil {
			buf.WriteByte('\n')
			_, _ = stdout.Write(buf.Bytes())
		}
	} else if !chat {
		printOutputs(stdout, result.Outputs)
	}
	if result.ConversationID != "" {
		_, _ = fmt.Fprintf(stderr, "conversation: %s\n", result.ConversationID)
	}
	if result.Status == "waiting" {
		// Not a failure: the run goes on once someone answers the form.
		for _, w := range result.Waits {
			_, _ = fmt.Fprintf(stderr, "run is waiting for a person: %s\n", w.Link)
		}
		if len(result.Waits) == 0 {
			_, _ = fmt.Fprintln(stderr, "run is waiting for a person")
		}
		return exitOK
	}
	if result.Status != "succeeded" {
		msg := "run " + result.Status
		if result.Error != "" {
			msg += ": " + result.Error
		}
		if result.ErrorCode != "" {
			msg += " [" + result.ErrorCode + "]"
		}
		if result.ErrorNode != "" {
			msg += " at node " + result.ErrorNode
		}
		_, _ = fmt.Fprintf(stderr, "mercuryctl: %s\n", msg)
		return exitAPI
	}
	return exitOK
}

func printNode(w io.Writer, n nodeEvent) {
	indent := ""
	if n.Parent != "" {
		indent = "  "
	}
	line := fmt.Sprintf("%s> %s (%s): %s", indent, n.Title, n.Type, n.Status)
	if n.Status != "running" && n.MS > 0 {
		line += fmt.Sprintf(" in %d ms", n.MS)
	}
	if n.Error != "" {
		line += ": " + n.Error
	}
	_, _ = fmt.Fprintln(w, line)
}

// printOutputs writes one "name: value" line per output, names sorted; text
// values are written as they are, others as JSON.
func printOutputs(w io.Writer, outputs map[string]any) {
	names := make([]string, 0, len(outputs))
	for k := range outputs {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		v := outputs[k]
		s, ok := v.(string)
		if !ok {
			b, _ := json.Marshal(v)
			s = string(b)
		}
		_, _ = fmt.Fprintf(w, "%s: %s\n", k, s)
	}
}
