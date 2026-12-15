package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"
)

const sample = ": ping\n\n" +
	"event: start\ndata: {\"a\":1}\n\n" +
	"event: message\ndata: line one\ndata: line two\n\n" +
	"data:no-space\n\n" +
	"event: end\ndata\n\n" +
	"event: dropped\ndata: no blank line\n"

var sampleWant = []sseEvent{
	{"start", `{"a":1}`},
	{"message", "line one\nline two"},
	{"message", "no-space"},
	{"end", ""},
}

func collect(t *testing.T, r io.Reader) []sseEvent {
	t.Helper()
	var got []sseEvent
	if err := readSSE(r, func(e sseEvent) error { got = append(got, e); return nil }); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestReadSSE(t *testing.T) {
	for name, text := range map[string]string{
		"LF":   sample,
		"CRLF": strings.ReplaceAll(sample, "\n", "\r\n"),
		"CR":   strings.ReplaceAll(sample, "\n", "\r"),
		"BOM":  "\ufeff" + sample,
	} {
		t.Run(name, func(t *testing.T) {
			if got := collect(t, strings.NewReader(text)); !reflect.DeepEqual(got, sampleWant) {
				t.Fatalf("whole: %q", got)
			}
			// One byte at a time: every chunk boundary, including CR|LF.
			if got := collect(t, iotest.OneByteReader(strings.NewReader(text))); !reflect.DeepEqual(got, sampleWant) {
				t.Fatalf("one byte at a time: %q", got)
			}
		})
	}
}

func TestReadSSEStopsOnCallbackError(t *testing.T) {
	boom := errors.New("boom")
	n := 0
	err := readSSE(strings.NewReader(sample), func(sseEvent) error { n++; return boom })
	if !errors.Is(err, boom) || n != 1 {
		t.Fatalf("err %v after %d events", err, n)
	}
}

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestParseArgs(t *testing.T) {
	e := env(map[string]string{"MERCURY_URL": "http://env:1/", "MERCURY_KEY": "mk-env"})
	o, err := parseArgs([]string{"chat", "hello there", "-c", "conv1", "-user", "u7", "-i", "name=Ann"}, e)
	if err != nil {
		t.Fatal(err)
	}
	if o.url != "http://env:1" || o.key != "mk-env" || o.query != "hello there" || o.conv != "conv1" || o.user != "u7" ||
		!reflect.DeepEqual([]string(o.inputs), []string{"name=Ann"}) {
		t.Fatalf("%+v", o)
	}
	// Flags win over the environment, before or after the command.
	o, err = parseArgs([]string{"-url", "https://a.example", "run", "-key", "mf-x", "-i", "a=1", "-i", "b:=2", "-json"}, e)
	if err != nil {
		t.Fatal(err)
	}
	if o.url != "https://a.example" || o.key != "mf-x" || !o.json || len(o.inputs) != 2 || o.user != "cli" {
		t.Fatalf("%+v", o)
	}
	// "--" ends the flags: a question may start with a dash.
	if o, err = parseArgs([]string{"chat", "--", "-what?"}, e); err != nil || o.query != "-what?" {
		t.Fatalf("%v %+v", err, o)
	}
	if o, err = parseArgs([]string{"version"}, env(nil)); err != nil || o.command != "version" {
		t.Fatalf("version: %v", err)
	}

	bad := map[string][]string{
		"no command":      {},
		"unknown command": {"frobnicate"},
		"no question":     {"chat"},
		"two questions":   {"chat", "a", "b"},
		"run with mk key": {"run", "-key", "mk-x"},
		"run with args":   {"run", "-key", "mf-x", "oops"},
		"bad flag":        {"chat", "-nope", "q"},
		"bad key prefix":  {"chat", "-key", "sk-x", "q"},
		"bad url":         {"chat", "-url", "localhost:8080", "q"},
	}
	for name, args := range bad {
		if _, err := parseArgs(args, e); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := parseArgs([]string{"chat", "q"}, env(nil)); err == nil || !strings.Contains(err.Error(), "MERCURY_URL") {
		t.Errorf("missing url: %v", err)
	}
	if _, err := parseArgs([]string{"chat", "q"}, env(map[string]string{"MERCURY_URL": "http://x"})); err == nil || !strings.Contains(err.Error(), "MERCURY_KEY") {
		t.Errorf("missing key: %v", err)
	}
}

func TestParseInputs(t *testing.T) {
	got, err := parseInputs([]string{"text=a=b", "n:=2", "list:=[1,\"x\"]", "empty="}, true)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"text": "a=b", "n": float64(2), "list": []any{float64(1), "x"}, "empty": ""}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%#v", got)
	}
	for _, bad := range []string{"novalue", "=x", ":=1", "n:={bad"} {
		if _, err := parseInputs([]string{bad}, true); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	if _, err := parseInputs([]string{"n:=2"}, false); err == nil {
		t.Error("an assistant takes text only")
	}
	if got, _ := parseInputs(nil, true); got != nil {
		t.Error("no inputs: nil map, so the field is left out")
	}
}

func TestExitCodes(t *testing.T) {
	var out, errb bytes.Buffer
	if c := run(context.Background(), []string{"version"}, env(nil), &out, &errb); c != exitOK || !strings.HasPrefix(out.String(), "mercuryctl ") {
		t.Fatalf("version: %d %q", c, out.String())
	}
	if c := run(context.Background(), []string{"chat"}, env(nil), &out, &errb); c != exitUsage {
		t.Fatalf("usage: %d", c)
	}
}

// fakeServer answers like Mercury's Service API.
type fakeServer struct {
	mu      sync.Mutex
	bodies  []map[string]any
	paths   []string
	stopped chan struct{}
}

func (f *fakeServer) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.bodies = append(f.bodies, body)
		f.paths = append(f.paths, r.URL.Path)
		f.mu.Unlock()
		auth := r.Header.Get("Authorization")
		if strings.HasSuffix(auth, "-bad") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":{"code":"invalid_api_key","message":"the API key is invalid or revoked"}}`)
			return
		}
		send := func(ev, data string) {
			fmt.Fprintf(w, "event: %s\r\ndata: %s\r\n\r\n", ev, data)
			w.(http.Flusher).Flush()
		}
		switch r.URL.Path {
		case "/api/v1/service/chat":
			w.Header().Set("Content-Type", "text/event-stream")
			send("start", `{"conversation_id":"c1","message_id":"m1"}`)
			fmt.Fprint(w, ": ping\n\n")
			send("message", `{"delta":"Hel"}`)
			send("message", `{"delta":"lo"}`)
			send("message_end", `{"conversation_id":"c1","message_id":"m1","status":"done"}`)
		case "/api/v1/service/flows/run":
			w.Header().Set("Content-Type", "text/event-stream")
			send("start", `{"run_id":"r1","conversation_id":""}`)
			send("node", `{"title":"Start","node_type":"start","status":"running"}`)
			send("node", `{"title":"Start","node_type":"start","status":"succeeded","ms":3}`)
			if in, _ := body["inputs"].(map[string]any); in["hang"] != nil {
				// Wait for the stop call, then finish as stopped.
				select {
				case <-f.stopped:
				case <-time.After(5 * time.Second):
				}
				send("done", `{"run_id":"r1","status":"stopped","outputs":{}}`)
				return
			}
			if in, _ := body["inputs"].(map[string]any); in["approve"] != nil {
				send("done", `{"run_id":"r1","status":"waiting","outputs":{},"waits":[{"id":"w1","node_id":"ask","title":"Approve","link":"https://m.example/w/w1","expires_at":"2026-12-17T10:00:00Z"}]}`)
				return
			}
			send("done", `{"run_id":"r1","status":"succeeded","outputs":{"result":"hi","n":2}}`)
		case "/api/v1/service/flows/runs/r1/stop":
			close(f.stopped)
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}
}

func newFake(t *testing.T) (*fakeServer, *httptest.Server) {
	f := &fakeServer{stopped: make(chan struct{})}
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	return f, srv
}

func TestChatCommand(t *testing.T) {
	f, srv := newFake(t)
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"-url", srv.URL, "-key", "mk-good", "chat", "-c", "c1", "hi"}, env(nil), &out, &errb)
	if code != exitOK || out.String() != "Hello\n" || !strings.Contains(errb.String(), "conversation: c1") {
		t.Fatalf("code %d out %q err %q", code, out.String(), errb.String())
	}
	want := map[string]any{"query": "hi", "user": "cli", "conversation_id": "c1", "stream": true}
	if !reflect.DeepEqual(f.bodies[0], want) {
		t.Fatalf("body %v", f.bodies[0])
	}
}

func TestBadKeyIsExitOne(t *testing.T) {
	_, srv := newFake(t)
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"-url", srv.URL, "-key", "mk-bad", "chat", "hi"}, env(nil), &out, &errb)
	if code != exitAPI || !strings.Contains(errb.String(), "401 invalid_api_key") {
		t.Fatalf("code %d err %q", code, errb.String())
	}
}

func TestRunCommand(t *testing.T) {
	f, srv := newFake(t)
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"run", "-url", srv.URL, "-key", "mf-good", "-i", "text=hi"}, env(nil), &out, &errb)
	if code != exitOK || out.String() != "n: 2\nresult: hi\n" {
		t.Fatalf("code %d out %q err %q", code, out.String(), errb.String())
	}
	if !strings.Contains(errb.String(), "> Start (start): succeeded in 3 ms") {
		t.Fatalf("progress %q", errb.String())
	}
	if want := map[string]any{"inputs": map[string]any{"text": "hi"}, "user": "cli", "stream": true}; !reflect.DeepEqual(f.bodies[0], want) {
		t.Fatalf("body %v", f.bodies[0])
	}

	out.Reset()
	code = run(context.Background(), []string{"run", "-url", srv.URL, "-key", "mf-good", "-json"}, env(nil), &out, &errb)
	var res map[string]any
	if code != exitOK || json.Unmarshal(out.Bytes(), &res) != nil || res["status"] != "succeeded" {
		t.Fatalf("json: %d %q", code, out.String())
	}
}

func TestRunWaitingIsExitZero(t *testing.T) {
	_, srv := newFake(t)
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"run", "-url", srv.URL, "-key", "mf-good", "-i", "approve=1"}, env(nil), &out, &errb)
	if code != exitOK || !strings.Contains(errb.String(), "run is waiting for a person: https://m.example/w/w1") {
		t.Fatalf("code %d out %q err %q", code, out.String(), errb.String())
	}
}

func TestRunInterruptStopsOnServer(t *testing.T) {
	f, srv := newFake(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		// "Ctrl+C" once the run has started.
		for {
			f.mu.Lock()
			n := len(f.paths)
			f.mu.Unlock()
			if n > 0 {
				time.Sleep(100 * time.Millisecond)
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	var out, errb bytes.Buffer
	code := run(ctx, []string{"run", "-url", srv.URL, "-key", "mf-good", "-i", "hang=1"}, env(nil), &out, &errb)
	if code != exitAPI || !strings.Contains(errb.String(), "run stopped") {
		t.Fatalf("code %d err %q", code, errb.String())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.paths) != 2 || f.paths[1] != "/api/v1/service/flows/runs/r1/stop" {
		t.Fatalf("paths %v", f.paths)
	}
}
