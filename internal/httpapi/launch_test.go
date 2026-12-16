package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"

	"mercury/internal/flow"
	"mercury/internal/launch"
	"mercury/internal/store"
)

// publishedAssistant registers Ann, adds a provider and publishes an
// assistant with its public link on. It returns her token, the orbit path,
// the assistant path and the public code.
func publishedAssistant(t *testing.T, e *env) (string, string, string, string) {
	t.Helper()
	llm := fakeOpenAI(t)
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	tok := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", tok, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	_, body := e.do(t, "POST", orbit+"/providers", tok, map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "sk-test-000000", "name": "Main"})
	cred := body["provider"].(map[string]any)["id"]
	_, body = e.do(t, "POST", orbit+"/assistants", tok, map[string]string{"name": "Support"})
	id := body["id"].(string)
	asst := orbit + "/assistants/" + id
	e.do(t, "PUT", asst, tok, map[string]any{"name": "Support", "config": map[string]any{
		"prompt": "Be kind", "greeting": "Hi there", "credential_id": cred, "model": "tiny"}})
	e.do(t, "POST", asst+"/publish", tok, map[string]string{})
	_, body = e.do(t, "PUT", asst+"/public", tok, map[string]any{"enabled": true})
	return tok, orbit, id, body["public"].(map[string]any)["code"].(string)
}

func chatOnce(t *testing.T, v *env, code, query string) [][2]string {
	t.Helper()
	req, _ := http.NewRequest("POST", v.srv.URL+"/api/v1/public/"+code+"/chat", strings.NewReader(`{"query":"`+query+`"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := v.client.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("chat: %v %v", err, resp)
	}
	return readSSE(t, resp)
}

func TestLaunchpadAndInsights(t *testing.T) {
	e := newEnv(t)
	tok, orbit, id, code := publishedAssistant(t, e)
	app := orbit + "/apps/" + id

	// Page settings: checked, saved, and shown on the public page.
	resp, body := e.do(t, "PUT", app+"/site", tok, map[string]any{"accent": "neon"})
	if resp.StatusCode != 422 {
		t.Fatalf("unknown accent: %d %v", resp.StatusCode, body)
	}
	resp, body = e.do(t, "PUT", app+"/site", tok, map[string]any{"title": "Help desk", "accent": "ocean", "icon": "🛟",
		"starters": []string{"Where is my order?", " "}, "feedback": true, "follow_ups": true, "branding": true,
		"annotations": map[string]any{"enabled": true, "threshold": 0.8}})
	if resp.StatusCode != 200 || len(body["starters"].([]any)) != 1 || body["access"] != "link" {
		t.Fatalf("site: %d %v", resp.StatusCode, body)
	}
	jar, _ := cookiejar.New(nil)
	v := &env{srv: e.srv, client: &http.Client{Jar: jar}}
	resp, body = v.do(t, "GET", "/api/v1/public/"+code, "", nil)
	site, _ := body["site"].(map[string]any)
	if resp.StatusCode != 200 || body["kind"] != "assistant" || site["title"] != "Help desk" || body["greeting"] != "Hi there" {
		t.Fatalf("page info: %d %v", resp.StatusCode, body)
	}
	if resp.Header.Get("X-Mercury-Visitor") == "" {
		t.Fatal("a new visitor gets an id for framed pages")
	}

	// A ready answer is given at once; other questions go to the model.
	resp, body = e.do(t, "POST", app+"/annotations", tok, map[string]string{"question": "Как вернуть товар?", "answer": "Напишите нам, вернём за 3 дня."})
	if resp.StatusCode != 201 {
		t.Fatalf("annotation: %d %v", resp.StatusCode, body)
	}
	ev := chatOnce(t, v, code, "как вернуть  товар")
	if len(ev) < 2 || !strings.Contains(ev[1][1], "вернём за 3 дня") || !strings.Contains(ev[len(ev)-1][1], `"annotated":true`) {
		t.Fatalf("ready answer events %v", ev)
	}
	ev = chatOnce(t, v, code, "hi")
	if len(ev) != 4 || ev[1][1] != `{"delta":"Hel"}` || strings.Contains(ev[3][1], "annotated") {
		t.Fatalf("model answer events %v", ev)
	}
	_, body = v.do(t, "GET", "/api/v1/public/"+code+"/conversations", "", nil)
	convs := body["data"].([]any)
	if len(convs) != 2 {
		t.Fatalf("conversations %v", body)
	}
	var modelMsg string
	for _, c := range convs {
		_, m := v.do(t, "GET", "/api/v1/public/"+code+"/conversations/"+c.(map[string]any)["id"].(string)+"/messages", "", nil)
		msg := m["data"].([]any)[0].(map[string]any)
		if msg["annotated"] != true {
			modelMsg = msg["id"].(string)
		}
	}
	_, list := e.do(t, "GET", app+"/annotations", tok, nil)
	if hits := list["data"].([]any)[0].(map[string]any)["hits"].(float64); hits != 1 {
		t.Fatalf("hits %v", hits)
	}

	// Feedback: the visitor rates their own answer; nobody else can.
	resp, _ = v.do(t, "POST", "/api/v1/public/"+code+"/feedback", "", map[string]any{"target_id": modelMsg, "rating": -1, "comment": "too short"})
	if resp.StatusCode != 204 {
		t.Fatalf("feedback: %d", resp.StatusCode)
	}
	other := &env{srv: e.srv, client: &http.Client{}}
	resp, _ = other.do(t, "POST", "/api/v1/public/"+code+"/feedback", "", map[string]any{"target_id": modelMsg, "rating": 1})
	if resp.StatusCode != 404 {
		t.Fatalf("someone else's feedback: %d", resp.StatusCode)
	}
	resp, body = v.do(t, "POST", "/api/v1/public/"+code+"/messages/"+modelMsg+"/follow-ups", "", map[string]any{})
	if fu, _ := body["data"].([]any); resp.StatusCode != 200 || len(fu) != 1 {
		t.Fatalf("follow-ups: %d %v", resp.StatusCode, body)
	}

	// Insights.
	resp, body = e.do(t, "GET", orbit+"/insights/stats?days=7", tok, nil)
	tot, _ := body["totals"].(map[string]any)
	if resp.StatusCode != 200 || tot["messages"].(float64) != 2 || tot["annotated"].(float64) != 1 || tot["dislikes"].(float64) != 1 ||
		tot["users"].(float64) != 1 || len(body["days"].([]any)) != 7 || len(body["apps"].([]any)) != 1 {
		t.Fatalf("stats: %d %v", resp.StatusCode, body)
	}
	_, body = e.do(t, "GET", orbit+"/insights/logs?rating=dislike", tok, nil)
	logs, _ := body["data"].([]any)
	if len(logs) != 1 || logs[0].(map[string]any)["comment"] != "too short" || logs[0].(map[string]any)["source"] != "web" {
		t.Fatalf("logs %v", body)
	}
	_, body = e.do(t, "GET", orbit+"/insights/logs?q=вернуть", tok, nil)
	if len(body["data"].([]any)) != 1 {
		t.Fatalf("search logs %v", body)
	}
	conv := logs[0].(map[string]any)["conversation_id"].(string)
	_, body = e.do(t, "GET", orbit+"/insights/conversations/"+conv, tok, nil)
	if len(body["data"].([]any)) != 1 {
		t.Fatalf("conversation %v", body)
	}
	req, _ := http.NewRequest("GET", e.srv.URL+orbit+"/insights/export?days=7&format=csv", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	r, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	csv, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if lines := strings.Count(string(csv), "\n"); lines != 3 || !strings.HasPrefix(string(csv), "\xef\xbb\xbftime,app") {
		t.Fatalf("export: %d lines %q", lines, csv)
	}
	resp, _ = e.do(t, "PUT", orbit+"/insights/retention", tok, map[string]int{"days": 5})
	if resp.StatusCode != 422 {
		t.Fatalf("odd retention: %d", resp.StatusCode)
	}
	resp, body = e.do(t, "PUT", orbit+"/insights/retention", tok, map[string]int{"days": 30})
	if resp.StatusCode != 200 || body["days"].(float64) != 30 {
		t.Fatalf("retention: %d %v", resp.StatusCode, body)
	}

	// Members-only pages need an account of the orbit.
	e.do(t, "PUT", app+"/site", tok, map[string]any{"access": "members"})
	resp, body = other.do(t, "GET", "/api/v1/public/"+code, "", nil)
	if resp.StatusCode != 401 || body["error"].(map[string]any)["code"] != "members_only" {
		t.Fatalf("anonymous on members page: %d %v", resp.StatusCode, body)
	}
	_, b := other.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "bob@example.com", "password": "correct horse", "name": "Bob"})
	resp, _ = other.do(t, "GET", "/api/v1/public/"+code, b["access_token"].(string), nil)
	if resp.StatusCode != 401 {
		t.Fatalf("stranger on members page: %d", resp.StatusCode)
	}
	resp, _ = other.do(t, "GET", "/api/v1/public/"+code, tok, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("member on members page: %d", resp.StatusCode)
	}
}

func TestBlueprintRoundTrip(t *testing.T) {
	e := newEnv(t)
	tok, orbit, id, _ := publishedAssistant(t, e)
	req, _ := http.NewRequest("GET", e.srv.URL+orbit+"/apps/"+id+"/blueprint", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	r, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(r.Body)
	r.Body.Close()
	text := string(data)
	_, a := e.do(t, "GET", orbit+"/assistants/"+id, tok, nil)
	cred := a["config"].(map[string]any)["credential_id"].(string)
	if r.StatusCode != 200 || !strings.Contains(text, "mercury: blueprint/1") || !strings.Contains(text, "credential_id: provider-1") ||
		strings.Contains(text, cred) || strings.Contains(text, "sk-test") {
		t.Fatalf("export %d:\n%s", r.StatusCode, text)
	}
	resp, body := e.do(t, "POST", orbit+"/blueprints", tok, map[string]string{"blueprint": text, "name": "Support copy"})
	if resp.StatusCode != 201 || body["kind"] != "assistant" || len(body["warnings"].([]any)) != 0 {
		t.Fatalf("import: %d %v", resp.StatusCode, body)
	}
	_, copy := e.do(t, "GET", orbit+"/assistants/"+body["id"].(string), tok, nil)
	cfg := copy["config"].(map[string]any)
	if copy["name"] != "Support copy" || cfg["credential_id"] != cred || cfg["prompt"] != "Be kind" {
		t.Fatalf("imported %v", copy)
	}
	resp, body = e.do(t, "POST", orbit+"/blueprints", tok, map[string]string{"blueprint": "hello: world"})
	if resp.StatusCode != 422 || body["error"].(map[string]any)["code"] != "blueprint_invalid" {
		t.Fatalf("junk import: %d %v", resp.StatusCode, body)
	}
}

func TestMCPServer(t *testing.T) {
	e := newEnv(t)
	tok, orbit, id, _ := publishedAssistant(t, e)
	_, body := e.do(t, "POST", orbit+"/assistants/"+id+"/api-keys", tok, map[string]string{"name": "MCP"})
	key := body["secret"].(string)
	rpc := func(key, payload string) (*http.Response, map[string]any) {
		req, _ := http.NewRequest("POST", e.srv.URL+"/mcp", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = decodeBody(resp.Body, &out)
		return resp, out
	}
	resp, out := rpc(key, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	if resp.StatusCode != 200 || out["result"].(map[string]any)["protocolVersion"] != "2025-06-18" {
		t.Fatalf("initialize: %d %v", resp.StatusCode, out)
	}
	resp, _ = rpc(key, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if resp.StatusCode != 202 {
		t.Fatalf("notification: %d", resp.StatusCode)
	}
	_, out = rpc(key, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	tools := out["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["name"] != "ask" {
		t.Fatalf("tools %v", out)
	}
	_, out = rpc(key, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"ask","arguments":{"query":"hi"}}}`)
	res := out["result"].(map[string]any)
	if res["isError"] == true || res["content"].([]any)[0].(map[string]any)["text"] != "Hello" {
		t.Fatalf("call %v", out)
	}
	_, out = rpc(key, `{"jsonrpc":"2.0","id":4,"method":"nope"}`)
	if out["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Fatalf("unknown method %v", out)
	}
	resp, _ = rpc("mk-wrong", `{"jsonrpc":"2.0","id":5,"method":"tools/list"}`)
	if resp.StatusCode != 401 {
		t.Fatalf("bad key transport: %d", resp.StatusCode)
	}
	resp, _ = rpc("", `{"jsonrpc":"2.0","id":6,"method":"tools/list"}`)
	if resp.StatusCode != 401 {
		t.Fatalf("no key: %d", resp.StatusCode)
	}
}

func TestEmbedAndFraming(t *testing.T) {
	e := newEnv(t)
	resp, err := e.client.Get(e.srv.URL + "/embed.js")
	if err != nil {
		t.Fatal(err)
	}
	js, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(js), "data-mercury") || len(js) > 6000 {
		t.Fatalf("embed.js: %d, %d bytes", resp.StatusCode, len(js))
	}
	resp, _ = e.client.Get(e.srv.URL + "/c/abc")
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors *") || resp.Header.Get("X-Frame-Options") != "" {
		t.Fatalf("public page must be framable: %q", csp)
	}
	for _, path := range []string{"/", "/c/a/b", "/c/a/b/c", "/c/", "/c/a%2Fb"} {
		resp, _ = e.client.Get(e.srv.URL + path)
		if resp.Header.Get("X-Frame-Options") != "DENY" || strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-ancestors *") {
			t.Fatalf("%s must never be framed", path)
		}
	}
}

func TestFramablePaths(t *testing.T) {
	for path, want := range map[string]bool{"/c/abc": true, "/c/abc/": true, "/c/A_b-9": true, "/c/a/b": false, "/c/": false, "/c": false, "/cx/abc": false, "/": false} {
		if framable(path) != want {
			t.Errorf("framable(%q) = %v", path, !want)
		}
	}
}

func TestPublicFlowPage(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Flows = flow.New(d.DB, d.Identity, nil, flow.Options{Log: d.Log}) })
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	tok := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", tok, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	_, f := e.do(t, "POST", orbit+"/flows", tok, map[string]string{"name": "Greeter", "kind": "flow"})
	path := orbit + "/flows/" + f["id"].(string)
	graph := map[string]any{"nodes": []any{
		map[string]any{"id": "start", "type": "start", "title": "Start", "position": map[string]int{}, "data": map[string]any{
			"inputs": []any{map[string]any{"name": "name", "label": "Your name", "type": "text", "required": true}}}},
		map[string]any{"id": "tpl", "type": "template", "title": "Text", "position": map[string]int{}, "data": map[string]any{"template": "Hi, {{ start.name }}!"}},
		map[string]any{"id": "end", "type": "end", "title": "Result", "position": map[string]int{}, "data": map[string]any{
			"outputs": []any{map[string]any{"name": "greeting", "value": "{{tpl.text}}"}}}},
	}, "edges": []any{
		map[string]any{"id": "e1", "source": "start", "target": "tpl"},
		map[string]any{"id": "e2", "source": "tpl", "target": "end"},
	}}
	resp, body := e.do(t, "PATCH", path, tok, map[string]any{"graph": graph, "revision": f["revision"]})
	if resp.StatusCode != 200 {
		t.Fatalf("save: %d %v", resp.StatusCode, body)
	}
	resp, body = e.do(t, "PUT", path+"/public", tok, map[string]any{"enabled": true})
	if resp.StatusCode != 409 {
		t.Fatalf("link before publishing: %d %v", resp.StatusCode, body)
	}
	if resp, body = e.do(t, "POST", path+"/publish", tok, map[string]any{}); resp.StatusCode != 200 {
		t.Fatalf("publish: %d %v", resp.StatusCode, body)
	}
	_, body = e.do(t, "PUT", path+"/public", tok, map[string]any{"enabled": true})
	code := body["public"].(map[string]any)["code"].(string)

	v := &env{srv: e.srv, client: &http.Client{}}
	resp, body = v.do(t, "GET", "/api/v1/public/"+code, "", nil)
	inputs, _ := body["inputs"].([]any)
	if resp.StatusCode != 200 || body["kind"] != launch.KindFlow || len(inputs) != 1 {
		t.Fatalf("flow page: %d %v", resp.StatusCode, body)
	}
	visitor := resp.Header.Get("X-Mercury-Visitor")
	resp, body = v.do(t, "POST", "/api/v1/public/"+code+"/run", "", map[string]any{"inputs": map[string]any{"name": "Ann"}, "stream": false},
		"X-Mercury-Visitor", visitor)
	if resp.StatusCode != 200 || body["outputs"].(map[string]any)["greeting"] != "Hi, Ann!" {
		t.Fatalf("run: %d %v", resp.StatusCode, body)
	}
	for _, k := range []string{"usage", "cost"} {
		if _, ok := body[k]; ok {
			t.Fatalf("public run leaks %s: %v", k, body)
		}
	}
	runID := body["run_id"].(string)
	resp, _ = v.do(t, "POST", "/api/v1/public/"+code+"/feedback", "", map[string]any{"target_id": runID, "rating": 1}, "X-Mercury-Visitor", visitor)
	if resp.StatusCode != 204 {
		t.Fatalf("rate run: %d", resp.StatusCode)
	}
	// Streamed runs show which step works, never what it holds.
	req, _ := http.NewRequest("POST", e.srv.URL+"/api/v1/public/"+code+"/run", strings.NewReader(`{"inputs":{"name":"Bo"}}`))
	req.Header.Set("Content-Type", "application/json")
	r, err := v.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	ev := readSSE(t, r)
	for _, x := range ev {
		if x[0] == "node" && (strings.Contains(x[1], `"inputs"`) || strings.Contains(x[1], `"outputs"`)) {
			t.Fatalf("node event leaks data: %s", x[1])
		}
	}
	if ev[len(ev)-1][0] != "done" || !strings.Contains(ev[len(ev)-1][1], "Hi, Bo!") {
		t.Fatalf("stream %v", ev)
	}
	for _, x := range ev {
		if x[0] == "done" && (strings.Contains(x[1], `"usage"`) || strings.Contains(x[1], `"cost"`)) {
			t.Fatalf("done event leaks usage: %s", x[1])
		}
		if x[0] == "node" && strings.Contains(x[1], "tokens_") {
			t.Fatalf("node event leaks usage: %s", x[1])
		}
	}
	_, body = e.do(t, "GET", orbit+"/insights/stats?days=1", tok, nil)
	if tot := body["totals"].(map[string]any); tot["runs"].(float64) != 2 || tot["likes"].(float64) != 1 {
		t.Fatalf("flow stats %v", body)
	}
}

func decodeBody(r io.Reader, v any) error { return json.NewDecoder(r).Decode(v) }

// The same browser is a different, unlinkable person to every app, and the id
// the browser keeps never reaches storage.
func TestVisitorIsPseudonymousPerApp(t *testing.T) {
	var db *store.DB
	e := newEnv(t, func(d *Deps) { db = d.DB })
	tok, orbit, idA, codeA := publishedAssistant(t, e)

	_, list := e.do(t, "GET", orbit+"/providers", tok, nil)
	cred := list["data"].([]any)[0].(map[string]any)["id"]
	_, body := e.do(t, "POST", orbit+"/assistants", tok, map[string]string{"name": "Second"})
	idB := body["id"].(string)
	asst := orbit + "/assistants/" + idB
	e.do(t, "PUT", asst, tok, map[string]any{"name": "Second", "config": map[string]any{
		"prompt": "Be kind", "greeting": "Hi", "credential_id": cred, "model": "tiny"}})
	e.do(t, "POST", asst+"/publish", tok, map[string]string{})
	_, body = e.do(t, "PUT", asst+"/public", tok, map[string]any{"enabled": true})
	codeB := body["public"].(map[string]any)["code"].(string)

	v := &env{srv: e.srv, client: &http.Client{}}
	resp, _ := v.do(t, "GET", "/api/v1/public/"+codeA, "", nil)
	raw := resp.Header.Get("X-Mercury-Visitor")
	if raw == "" {
		t.Fatal("no visitor id")
	}
	chat := func(code, q string) {
		req, _ := http.NewRequest("POST", e.srv.URL+"/api/v1/public/"+code+"/chat", strings.NewReader(`{"query":"`+q+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Mercury-Visitor", raw)
		resp, err := v.client.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("chat: %v %v", err, resp)
		}
		readSSE(t, resp)
	}
	chat(codeA, "one")
	chat(codeA, "two")
	chat(codeB, "three")
	users := func(id string) []string {
		rows, err := db.R.Query(`SELECT DISTINCT end_user FROM conversations WHERE assistant_id = ?`, id)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var u string
			rows.Scan(&u)
			out = append(out, u)
		}
		return out
	}
	a, b := users(idA), users(idB)
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("end users: %v %v (same app must be stable)", a, b)
	}
	if a[0] == b[0] {
		t.Fatalf("one visitor id is the same person in two apps: %s", a[0])
	}
	if strings.Contains(a[0], raw) || strings.Contains(b[0], raw) {
		t.Fatal("the browser's visitor id is stored")
	}
	// The visitor still sees their own conversation in each app.
	_, got := v.do(t, "GET", "/api/v1/public/"+codeA+"/conversations", "", nil, "X-Mercury-Visitor", raw)
	if len(got["data"].([]any)) != 2 {
		t.Fatalf("own conversations: %v", got)
	}
}
