package httpapi

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"mercury/internal/flow"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestWaitsOverHTTP(t *testing.T) {
	logs := &lockedBuffer{}
	e := newEnv(t, func(d *Deps) {
		d.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		d.Flows = flow.New(d.DB, d.Identity, nil, flow.Options{Log: d.Log, PublicURL: "http://mercury.test"})
	})
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	tok := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", tok, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	_, f := e.do(t, "POST", orbit+"/flows", tok, map[string]string{"name": "Approvals", "kind": "flow"})
	path := orbit + "/flows/" + f["id"].(string)
	graph := map[string]any{"nodes": []any{
		map[string]any{"id": "start", "type": "start", "title": "Start", "position": map[string]int{}, "data": map[string]any{
			"inputs": []any{map[string]any{"name": "item", "label": "Item", "type": "text", "required": true}}}},
		map[string]any{"id": "review", "type": "human", "title": "Review", "position": map[string]int{}, "data": map[string]any{
			"title": "Buy {{start.item}}?", "message": "Someone wants {{start.item}}", "submit_label": "Decide",
			"timeout_hours": 24, "on_timeout": "fail", "notify": map[string]any{"email": "", "telegram_chat": ""},
			"fields": []any{
				map[string]any{"name": "ok", "label": "Approve", "type": "checkbox"},
				map[string]any{"name": "note", "label": "Note", "type": "text", "required": true},
			}}},
		map[string]any{"id": "end", "type": "end", "title": "Result", "position": map[string]int{}, "data": map[string]any{
			"outputs": []any{map[string]any{"name": "ok", "value": "{{review.ok}}"}, map[string]any{"name": "by", "value": "{{review.responded_by}}"}}}},
	}, "edges": []any{
		map[string]any{"id": "e1", "source": "start", "target": "review"},
		map[string]any{"id": "e2", "source": "review", "target": "end"},
	}}
	if resp, body := e.do(t, "PATCH", path, tok, map[string]any{"graph": graph, "revision": f["revision"]}); resp.StatusCode != 200 {
		t.Fatalf("save: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "POST", path+"/publish", tok, map[string]any{}); resp.StatusCode != 200 {
		t.Fatalf("publish: %d %v", resp.StatusCode, body)
	}
	_, body := e.do(t, "POST", path+"/api-keys", tok, map[string]string{"name": "k"})
	secret := body["secret"].(string)

	// The Service API, blocking: the run waits and says where to answer.
	resp, body := e.do(t, "POST", "/api/v1/service/flows/run", secret, map[string]any{"inputs": map[string]any{"item": "a chair"}, "stream": false})
	waits, _ := body["waits"].([]any)
	if resp.StatusCode != 200 || body["status"] != "waiting" || len(waits) != 1 {
		t.Fatalf("run: %d %v", resp.StatusCode, body)
	}
	runID := body["run_id"].(string)
	w := waits[0].(map[string]any)
	link := w["link"].(string)
	token, ok := strings.CutPrefix(link, "http://mercury.test/w/")
	if !ok || w["node_id"] != "review" || w["title"] != "Buy a chair?" || w["expires_at"] == "" || w["id"] == "" {
		t.Fatalf("wait %v", w)
	}

	// The page behind the link: no account needed.
	anon := &env{srv: e.srv, client: &http.Client{}}
	resp, body = anon.do(t, "GET", "/api/v1/public/waits/"+token, "", nil)
	fields, _ := body["fields"].([]any)
	if resp.StatusCode != 200 || body["flow_name"] != "Approvals" || body["title"] != "Buy a chair?" || body["message"] != "Someone wants a chair" ||
		body["submit_label"] != "Decide" || body["status"] != "waiting" || body["expires_at"] == nil || len(fields) != 2 {
		t.Fatalf("public wait: %d %v", resp.StatusCode, body)
	}
	if resp, _ = anon.do(t, "GET", "/api/v1/public/waits/fw_unknown", "", nil); resp.StatusCode != 404 {
		t.Fatalf("unknown token: %d", resp.StatusCode)
	}
	if resp, _ = anon.do(t, "POST", "/api/v1/public/waits/fw_unknown", "", map[string]any{"values": map[string]any{"note": "x"}}); resp.StatusCode != 404 {
		t.Fatalf("unknown token answer: %d", resp.StatusCode)
	}
	resp, body = anon.do(t, "POST", "/api/v1/public/waits/"+token, "", map[string]any{"values": map[string]any{"ok": true}})
	er, _ := body["error"].(map[string]any)
	if resp.StatusCode != 422 || er["code"] != "validation" || er["field"] != "values.note" {
		t.Fatalf("missing field: %d %v", resp.StatusCode, body)
	}
	if resp, _ = anon.do(t, "POST", "/api/v1/public/waits/"+token, "", map[string]any{"values": map[string]any{}, "extra": 1}); resp.StatusCode != 400 {
		t.Fatalf("unknown body field: %d", resp.StatusCode)
	}
	resp, body = anon.do(t, "POST", "/api/v1/public/waits/"+token, "", map[string]any{"values": map[string]any{"ok": true, "note": "go"}})
	if resp.StatusCode != 200 || body["status"] != "answered" {
		t.Fatalf("answer: %d %v", resp.StatusCode, body)
	}
	resp, body = anon.do(t, "POST", "/api/v1/public/waits/"+token, "", map[string]any{"values": map[string]any{"ok": true, "note": "again"}})
	if er, _ := body["error"].(map[string]any); resp.StatusCode != 409 || er["code"] != "wait_closed" {
		t.Fatalf("second answer: %d %v", resp.StatusCode, body)
	}
	run := waitRun(t, e, tok, path+"/runs/"+runID, "succeeded")
	if out := run["outputs"].(map[string]any); out["ok"] != true || out["by"] != "link" {
		t.Fatalf("run %v", run)
	}
	_, body = anon.do(t, "GET", "/api/v1/public/waits/"+token, "", nil)
	if body["status"] != "answered" {
		t.Fatalf("public wait after answer %v", body)
	}

	// Streaming: the waiting step, then done with the waits.
	req, _ := http.NewRequest("POST", e.srv.URL+"/api/v1/service/flows/run", strings.NewReader(`{"inputs":{"item":"a desk"}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	r, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	ev := readSSE(t, r)
	sawWaiting := false
	for _, x := range ev {
		if x[0] == "node" && strings.Contains(x[1], `"status":"waiting"`) && strings.Contains(x[1], `"node_id":"review"`) {
			sawWaiting = true
		}
	}
	last := ev[len(ev)-1]
	if !sawWaiting || last[0] != "done" || !strings.Contains(last[1], `"status":"waiting"`) || !strings.Contains(last[1], `"waits":[`) {
		t.Fatalf("stream %v", ev)
	}

	// The console: list the waits, answer one as a member.
	_, body = e.do(t, "GET", path+"/waits?status=waiting", tok, nil)
	data, _ := body["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("waiting list %v", body)
	}
	cw := data[0].(map[string]any)
	for _, k := range []string{"id", "run_id", "node_id", "title", "message", "fields", "status", "created_at", "expires_at", "answered_at",
		"responded_by", "values", "notify_error"} {
		if _, ok := cw[k]; !ok {
			t.Fatalf("console wait lacks %s: %v", k, cw)
		}
	}
	if cw["status"] != "waiting" || cw["message"] != "Someone wants a desk" {
		t.Fatalf("console wait %v", cw)
	}
	resp, body = e.do(t, "POST", path+"/waits/"+cw["id"].(string)+"/respond", tok, map[string]any{"values": map[string]any{"note": "fine"}})
	if resp.StatusCode != 200 || body["status"] != "answered" {
		t.Fatalf("respond: %d %v", resp.StatusCode, body)
	}
	resp, body = e.do(t, "POST", path+"/waits/"+cw["id"].(string)+"/respond", tok, map[string]any{"values": map[string]any{"note": "fine"}})
	if resp.StatusCode != 409 {
		t.Fatalf("respond twice: %d %v", resp.StatusCode, body)
	}
	run = waitRun(t, e, tok, path+"/runs/"+cw["run_id"].(string), "succeeded")
	if out := run["outputs"].(map[string]any); out["by"] != "ann@example.com" || out["ok"] != false {
		t.Fatalf("run %v", run)
	}
	_, body = e.do(t, "GET", path+"/waits", tok, nil)
	if data, _ := body["data"].([]any); len(data) != 2 || data[0].(map[string]any)["responded_by"] != "ann@example.com" {
		t.Fatalf("all waits %v", body)
	}
	if resp, _ = e.do(t, "GET", path+"/waits?status=nope", tok, nil); resp.StatusCode != 422 {
		t.Fatalf("bad filter: %d", resp.StatusCode)
	}

	// Stopping a waiting run through the Service API.
	_, body = e.do(t, "POST", "/api/v1/service/flows/run", secret, map[string]any{"inputs": map[string]any{"item": "a lamp"}, "stream": false})
	third := body["run_id"].(string)
	if resp, _ = e.do(t, "POST", "/api/v1/service/flows/runs/"+third+"/stop", secret, nil); resp.StatusCode != 204 {
		t.Fatalf("stop: %d", resp.StatusCode)
	}
	waitRun(t, e, tok, path+"/runs/"+third, "stopped")
	token3, _ := strings.CutPrefix(body["waits"].([]any)[0].(map[string]any)["link"].(string), "http://mercury.test/w/")
	if _, body = anon.do(t, "GET", "/api/v1/public/waits/"+token3, "", nil); body["status"] != "cancelled" {
		t.Fatalf("wait of a stopped run %v", body)
	}

	// Tokens never reach the log.
	out := logs.String()
	if strings.Contains(out, token) || strings.Contains(out, token3) {
		t.Fatal("a wait token is in the log")
	}
	if !strings.Contains(out, "/api/v1/public/waits/[redacted]") {
		t.Fatalf("no redacted wait path in the log:\n%s", out)
	}
	if got := redactPath("/w/fw_secret"); got != "/w/[redacted]" {
		t.Fatalf("redact: %s", got)
	}
}

// waitRun polls a run until it has the status.
func waitRun(t *testing.T, e *env, tok, path, status string) map[string]any {
	t.Helper()
	var body map[string]any
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		_, body = e.do(t, "GET", path, tok, nil)
		if body["status"] == status {
			return body
		}
	}
	t.Fatalf("run never got %s: %v", status, body)
	return nil
}

// A public app page runs the flow for a visitor: the visitor is told the
// run waits but does not get the link, which would let them answer.
func TestPublicPageHidesWaitLinks(t *testing.T) {
	e := newEnv(t, func(d *Deps) {
		d.Flows = flow.New(d.DB, d.Identity, nil, flow.Options{Log: d.Log, PublicURL: "http://mercury.test"})
	})
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	tok := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", tok, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	_, f := e.do(t, "POST", orbit+"/flows", tok, map[string]string{"name": "Ask", "kind": "flow"})
	path := orbit + "/flows/" + f["id"].(string)
	graph := map[string]any{"nodes": []any{
		map[string]any{"id": "start", "type": "start", "title": "Start", "position": map[string]int{}, "data": map[string]any{"inputs": []any{}}},
		map[string]any{"id": "h", "type": "human", "title": "Check", "position": map[string]int{}, "data": map[string]any{
			"fields": []any{map[string]any{"name": "ok", "label": "OK", "type": "checkbox"}}}},
	}, "edges": []any{map[string]any{"id": "e1", "source": "start", "target": "h"}}}
	e.do(t, "PATCH", path, tok, map[string]any{"graph": graph, "revision": f["revision"]})
	e.do(t, "POST", path+"/publish", tok, map[string]any{})
	_, body := e.do(t, "PUT", path+"/public", tok, map[string]any{"enabled": true})
	code := body["public"].(map[string]any)["code"].(string)
	v := &env{srv: e.srv, client: &http.Client{}}
	resp, body := v.do(t, "POST", "/api/v1/public/"+code+"/run", "", map[string]any{"inputs": map[string]any{}, "stream": false})
	waits, _ := body["waits"].([]any)
	if resp.StatusCode != 200 || body["status"] != "waiting" || len(waits) != 1 {
		t.Fatalf("run: %d %v", resp.StatusCode, body)
	}
	if l, _ := waits[0].(map[string]any)["link"].(string); l != "" {
		t.Fatalf("the visitor got the link %q", l)
	}
}
