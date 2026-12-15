package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"mercury/internal/egress"
	"mercury/internal/events"
	"mercury/internal/flow"
	"mercury/internal/identity"
	"mercury/internal/jobs"
	"mercury/internal/metrics"
	"mercury/internal/secrets"
	"mercury/internal/store"
	"mercury/internal/studio"
	"mercury/internal/trigger"
)

// newTriggerEnv is newEnv with flows and triggers; triggers need the same
// keyring as identity to seal webhook secrets with the orbit's data key.
func newTriggerEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	rand.Read(key)
	kr, _ := secrets.NewKeyring(key)
	ids, err := identity.NewService(db, kr, identity.NewPasswordHasher(2), nil)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	flows := flow.New(db, ids, nil, flow.Options{Log: log})
	d := Deps{
		Log: log, DB: db, Identity: ids, Bus: events.NewBus(64),
		Studio: studio.New(db, kr, ids, egress.NewClient(egress.Options{AllowPrivate: true}), nil), Metrics: metrics.New(),
		SPA: http.NotFoundHandler(), Version: "test", PublicURL: "http://mercury.test", AllowSignup: true,
		Flows:    flows,
		Triggers: trigger.New(db, kr, ids, flows, jobs.NewQueue(db, log), trigger.Options{Log: log}),
	}
	srv := httptest.NewServer(New(d))
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	return &env{srv: srv, client: &http.Client{Jar: jar}}
}

func (e *env) hook(t *testing.T, url string, body []byte, sig string) (*http.Response, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest("POST", url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if sig != "" {
		ts, sig, _ := strings.Cut(sig, " ")
		req.Header.Set(trigger.TimestampHeader, ts)
		req.Header.Set(trigger.SignatureHeader, sig)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = decodeBody(resp.Body, &out)
	return resp, out
}

func TestTriggersOverHTTP(t *testing.T) {
	e := newTriggerEnv(t)
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	ann := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", ann, nil)
	orbitID := list["data"].([]any)[0].(map[string]any)["id"].(string)
	orbit := "/api/v1/orbits/" + orbitID
	_, f := e.do(t, "POST", orbit+"/flows", ann, map[string]string{"name": "Greeter", "kind": "flow"})
	path := orbit + "/flows/" + f["id"].(string)
	graph := map[string]any{"nodes": []any{
		map[string]any{"id": "start", "type": "start", "title": "Start", "position": map[string]int{}, "data": map[string]any{
			"inputs": []any{map[string]any{"name": "name", "label": "Name", "type": "text", "required": true}}}},
		map[string]any{"id": "tpl", "type": "template", "title": "Text", "position": map[string]int{}, "data": map[string]any{"template": "Hi, {{ start.name }}!"}},
		map[string]any{"id": "end", "type": "end", "title": "Result", "position": map[string]int{}, "data": map[string]any{
			"outputs": []any{map[string]any{"name": "greeting", "value": "{{tpl.text}}"}}}},
	}, "edges": []any{
		map[string]any{"id": "e1", "source": "start", "target": "tpl"},
		map[string]any{"id": "e2", "source": "tpl", "target": "end"},
	}}
	if resp, body := e.do(t, "PATCH", path, ann, map[string]any{"graph": graph, "revision": f["revision"]}); resp.StatusCode != 200 {
		t.Fatalf("save: %d %v", resp.StatusCode, body)
	}
	webhook := map[string]any{"kind": "webhook", "name": "CRM"}
	if resp, body := e.do(t, "POST", path+"/triggers", ann, webhook); resp.StatusCode != http.StatusConflict {
		t.Fatalf("trigger before publishing: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "POST", path+"/publish", ann, map[string]any{}); resp.StatusCode != 200 {
		t.Fatalf("publish: %d %v", resp.StatusCode, body)
	}

	// A viewer sees triggers but cannot make them.
	_, inv := e.do(t, "POST", orbit+"/invites", ann, map[string]string{"email": "bob@example.com", "role": "viewer"})
	invURL := inv["url"].(string)
	_, b := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "bob@example.com", "password": "correct horse", "name": "Bob"})
	bob := b["access_token"].(string)
	if resp, body := e.do(t, "POST", "/api/v1/invites/"+invURL[strings.LastIndex(invURL, "/")+1:]+"/accept", bob, nil); resp.StatusCode != 200 {
		t.Fatalf("accept: %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, "POST", path+"/triggers", bob, webhook); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer create: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "GET", path+"/triggers", bob, nil); resp.StatusCode != 200 {
		t.Fatalf("viewer list: %d", resp.StatusCode)
	}

	resp, body := e.do(t, "POST", path+"/triggers", ann, webhook)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create webhook: %d %v", resp.StatusCode, body)
	}
	wh := body["webhook"].(map[string]any)
	triggerID := body["trigger"].(map[string]any)["id"].(string)
	url, secret := wh["url"].(string), wh["secret"].(string)
	token := url[strings.LastIndex(url, "/")+1:]
	if !strings.HasPrefix(url, "http://mercury.test/api/v1/hooks/wh_") || !strings.HasPrefix(secret, "whsec_") {
		t.Fatalf("webhook %v", wh)
	}
	if got := redactPath("/api/v1/hooks/" + token); strings.Contains(got, token) {
		t.Fatalf("token in the access log: %s", got)
	}
	_, body = e.do(t, "GET", path+"/triggers", ann, nil)
	if raw, _ := json.Marshal(body); strings.Contains(string(raw), secret) || strings.Contains(string(raw), token) {
		t.Fatalf("secret or token in the list: %s", raw)
	}

	hookURL := e.srv.URL + "/api/v1/hooks/" + token
	payload := []byte(`{"name":"Ann","junk":"ignored"}`)
	// sign gives "<timestamp> <signature>"; hook splits it into the two headers.
	sign := func(b []byte) string {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		return ts + " sha256=" + hex.EncodeToString(trigger.Sign(secret, ts, b))
	}

	if resp, _ := e.hook(t, hookURL, payload, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unsigned: %d", resp.StatusCode)
	}
	if resp, _ := e.hook(t, hookURL, payload, sign([]byte(`{"name":"Eve"}`))); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong signature: %d", resp.StatusCode)
	}
	if resp, _ := e.hook(t, e.srv.URL+"/api/v1/hooks/wh_unknown", payload, sign(payload)); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown token: %d", resp.StatusCode)
	}
	if resp, body := e.hook(t, hookURL, []byte(`{}`), sign([]byte(`{}`))); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("missing input: %d %v", resp.StatusCode, body)
	}
	resp, body = e.hook(t, hookURL, payload, sign(payload))
	if resp.StatusCode != http.StatusAccepted || body["run_id"] == "" {
		t.Fatalf("fire: %d %v", resp.StatusCode, body)
	}
	runID := body["run_id"].(string)

	// The run lands in the flow's normal history.
	deadline := time.Now().Add(5 * time.Second)
	var run map[string]any
	for {
		_, run = e.do(t, "GET", path+"/runs/"+runID, ann, nil)
		if run["status"] != "running" || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if run["status"] != "succeeded" || run["source"] != "trigger" || run["outputs"].(map[string]any)["greeting"] != "Hi, Ann!" {
		t.Fatalf("run %v", run)
	}
	if _, ok := run["inputs"].(map[string]any)["junk"]; ok {
		t.Fatalf("unknown body keys became inputs: %v", run["inputs"])
	}
	for {
		_, body = e.do(t, "GET", path+"/triggers", ann, nil)
		tr := body["data"].([]any)[0].(map[string]any)
		if tr["last_status"] == "succeeded" && tr["last_run_id"] == runID {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("trigger status %v", tr)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Rotation retires the old address; turning the hook off hides it.
	resp, body = e.do(t, "POST", path+"/triggers/"+triggerID+"/rotate", ann, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("rotate: %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.hook(t, hookURL, payload, sign(payload)); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("old address after rotation: %d", resp.StatusCode)
	}
	wh = body["webhook"].(map[string]any)
	newURL := e.srv.URL + "/api/v1/hooks/" + wh["token"].(string)
	secret = wh["secret"].(string)
	if resp, _ := e.hook(t, newURL, payload, sign(payload)); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("new address: %d", resp.StatusCode)
	}
	if resp, body := e.do(t, "PATCH", path+"/triggers/"+triggerID, ann, map[string]any{"enabled": false}); resp.StatusCode != 200 || body["enabled"] != false {
		t.Fatalf("disable: %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.hook(t, newURL, payload, sign(payload)); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("disabled hook: %d", resp.StatusCode)
	}

	// Schedules come back with their next run.
	resp, body = e.do(t, "POST", path+"/triggers", ann, map[string]any{"kind": "schedule", "cron": "0 9 * * 1",
		"timezone": "Europe/Moscow", "inputs": map[string]any{"name": "team"}})
	if resp.StatusCode != http.StatusCreated || body["trigger"].(map[string]any)["next_run_at"] == nil || body["webhook"] != nil {
		t.Fatalf("schedule: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "POST", path+"/triggers", ann, map[string]any{"kind": "schedule", "cron": "@every 10s"}); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("too often: %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, "DELETE", path+"/triggers/"+triggerID, ann, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
}
