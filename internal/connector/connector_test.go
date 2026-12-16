package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mercury/internal/egress"
	"mercury/internal/identity"
	"mercury/internal/secrets"
	"mercury/internal/store"
)

type roles map[string]string

func (r roles) Role(_ context.Context, _, account string) (string, error) {
	if role, ok := r[account]; ok {
		return role, nil
	}
	return "", identity.ErrForbidden
}

func setup(t *testing.T, allowPrivate bool) (*Service, *store.DB) {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	keys, err := secrets.NewKeyring(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	dek, _ := keys.NewWrappedDEK()
	db.W.Exec(`INSERT INTO orbits(id, name, created_at) VALUES ('o1', 'Orbit', 0)`)
	if _, err := db.W.Exec(`INSERT INTO secrets_keys(orbit_id, wrapped_dek, created_at) VALUES ('o1', ?, 0)`, dek); err != nil {
		t.Fatal(err)
	}
	client := egress.NewClient(egress.Options{AllowPrivate: allowPrivate})
	s := New(db, keys, roles{"admin": identity.RoleAdmin, "editor": identity.RoleEditor, "viewer": identity.RoleViewer},
		client, Options{Public: client})
	t.Cleanup(s.Close)
	return s, db
}

func TestCalculator(t *testing.T) {
	cases := map[string]string{
		"2+2*2":                "6",
		"(1250 * 12) / 7":      "2142.85714286",
		"0.1+0.2":              "0.3",
		"2^3^2":                "512",
		"-2^2":                 "-4",
		"round(sqrt(2), 4)":    "1.4142",
		"max(1, 7, 3) % 4":     "3",
		"10 : 4":               "2.5",
		"1e3 + 1_000":          "2000",
		"pi * 2":               "6.28318530718",
		"abs(-5) + floor(2.7)": "7",
	}
	for expr, want := range cases {
		v, err := evaluate(expr)
		if err != nil {
			t.Errorf("%s: %v", expr, err)
			continue
		}
		if got := formatNumber(v); got != want {
			t.Errorf("%s = %s, want %s", expr, got, want)
		}
	}
	for _, bad := range []string{"1/0", "2+", "foo(1)", "(1", "sqrt(-1)", strings.Repeat("(", 70) + "1" + strings.Repeat(")", 70)} {
		if _, err := evaluate(bad); err == nil {
			t.Errorf("%s: want an error", bad)
		}
	}
}

func TestBuiltins(t *testing.T) {
	s, _ := setup(t, true)
	s.now = func() time.Time { return time.Date(2026, 3, 9, 7, 30, 0, 0, time.UTC) }
	ctx := context.Background()
	tools, err := s.Bind(ctx, "o1", []Ref{{Connector: Builtin}})
	if err != nil || len(tools) != 4 {
		t.Fatalf("builtins: %d %v", len(tools), err)
	}
	run := func(name, args string) Output {
		for _, b := range tools {
			if b.Name == name {
				out, err := b.Run(ctx, json.RawMessage(args))
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				return out
			}
		}
		t.Fatalf("no tool %s", name)
		return Output{}
	}
	if out := run("current_time", `{"timezone":"Asia/Tashkent"}`); !strings.Contains(out.Text, "2026-03-09 12:30:00, Monday") {
		t.Errorf("time: %q", out.Text)
	}
	if out := run("calculator", `{"expression":"(17+3)*1.5"}`); out.Text != "30" {
		t.Errorf("calc: %q", out.Text)
	}
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api" {
			w.Header().Set("Content-Type", "application/json")
			body, _ := io.ReadAll(r.Body)
			fmt.Fprintf(w, `{"method":%q,"got":%s}`, r.Method, body)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<html><head><title>T</title><script>evil()</script></head><body><h1>Доставка</h1><p>Бесплатно от 3000 ₽.</p></body></html>`)
	}))
	defer page.Close()
	if out := run("read_page", `{"url":"`+page.URL+`/"}`); !strings.Contains(out.Text, "Бесплатно от 3000") || strings.Contains(out.Text, "evil") {
		t.Errorf("read_page: %q", out.Text)
	}
	if out := run("http_request", `{"method":"POST","url":"`+page.URL+`/api","body":"{\"a\":1}"}`); !strings.Contains(out.Text, `"got":{"a":1}`) {
		t.Errorf("http_request: %q", out.Text)
	}

	// Without AllowPrivate, tools cannot reach the local network.
	strict, _ := setup(t, false)
	tools, _ = strict.Bind(ctx, "o1", []Ref{{Connector: Builtin, Tools: []string{"read_page"}}})
	_, err = tools[0].Run(ctx, json.RawMessage(`{"url":"`+page.URL+`"}`))
	if !egress.IsBlocked(err) || !strings.Contains(Describe(err), "private network") {
		t.Errorf("want a blocked address, got %v", err)
	}
}

const petSpec = `
openapi: 3.0.3
info: {title: Pets, version: "1"}
servers:
  - url: "{scheme}://example.invalid/v1"
    variables: {scheme: {default: https}}
paths:
  /pets:
    get:
      operationId: listPets
      summary: List pets
      parameters:
        - {name: limit, in: query, schema: {type: integer}}
        - {name: tag, in: query, schema: {type: array, items: {type: string}}}
      responses: {200: {description: ok}}
    post:
      operationId: createPet
      summary: Add a pet
      requestBody:
        required: true
        content:
          application/json:
            schema: {$ref: "#/components/schemas/Pet"}
      responses: {201: {description: created}}
  /pets/{petId}:
    parameters:
      - {name: petId, in: path, required: true, schema: {type: string}}
    get:
      summary: Get one pet
      responses: {200: {description: ok}}
    put:
      operationId: uploadPhoto
      requestBody:
        required: true
        content:
          multipart/form-data:
            schema: {type: object}
      responses: {200: {description: ok}}
components:
  schemas:
    Pet:
      type: object
      required: [name]
      properties:
        name: {type: string, example: Rex}
        parent: {$ref: "#/components/schemas/Pet"}
`

func TestOpenAPIParse(t *testing.T) {
	doc, err := parseOpenAPI([]byte(petSpec))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, tl := range doc.tools {
		names = append(names, tl.Name)
	}
	// uploadPhoto needs a file upload, which agents cannot build.
	if strings.Join(names, ",") != "listPets,createPet,get_pets_petId" {
		t.Fatalf("tools: %v", names)
	}
	base, err := doc.baseURL(Config{})
	if err != nil || base != "https://example.invalid/v1" {
		t.Fatalf("base %q %v", base, err)
	}
	create := doc.tools[1]
	var schema map[string]any
	json.Unmarshal(create.Schema, &schema)
	body := schema["properties"].(map[string]any)["body"].(map[string]any)
	parent := body["properties"].(map[string]any)["parent"].(map[string]any)
	if parent["description"] != "(nested Pet)" || body["properties"].(map[string]any)["name"].(map[string]any)["example"] != nil {
		t.Errorf("schema not resolved: %s", create.Schema)
	}
	if fmt.Sprint(schema["required"]) != "[body]" || create.ReadOnly || !doc.tools[0].ReadOnly {
		t.Errorf("required/readOnly: %s", create.Schema)
	}
	if !strings.Contains(doc.tools[2].Schema.String(), `"required":["petId"]`) {
		t.Errorf("path param: %s", doc.tools[2].Schema)
	}

	for _, bad := range []string{`{"swagger":"2.0"}`, `not: [valid`, `{"openapi":"3.0.0","paths":{}}`} {
		if _, err := parseOpenAPI([]byte(bad)); err == nil {
			t.Errorf("%s: want an error", bad)
		}
	}
}

func TestOpenAPIConnector(t *testing.T) {
	s, db := setup(t, true)
	ctx := context.Background()
	var seen []string
	var mu sync.Mutex
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" key="+r.Header.Get("X-Api-Key")+" "+string(body))
		mu.Unlock()
		if r.Header.Get("X-Api-Key") != "s3cret-key-12345" {
			w.WriteHeader(401)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/404") {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"error":"no such pet"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer api.Close()

	secret := "s3cret-key-12345"
	in := Input{Kind: KindOpenAPI, Name: "Pets", Spec: petSpec, Secret: &secret,
		Config: Config{URL: api.URL + "/v1", Auth: "header", AuthName: "X-Api-Key"}}
	if _, err := s.Create(ctx, "o1", "editor", in); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("editor created a connector: %v", err)
	}
	c, err := s.Create(ctx, "o1", "admin", in)
	if err != nil {
		t.Fatal(err)
	}
	if !c.HasSecret || c.SecretHint != "2345" || len(c.Tools) != 3 {
		t.Fatalf("connector: %+v", c)
	}
	var raw []byte
	db.R.QueryRow(`SELECT enc_auth FROM connectors WHERE id = ?`, c.ID).Scan(&raw)
	if strings.Contains(string(raw), secret) {
		t.Fatal("secret stored in plain text")
	}

	out, err := s.Try(ctx, "o1", "editor", c.ID, "listPets", json.RawMessage(`{"limit":2,"tag":["cat","dog"]}`))
	if err != nil || out.IsError || !strings.Contains(out.Text, `{"ok":true}`) {
		t.Fatalf("listPets: %+v %v", out, err)
	}
	s.Try(ctx, "o1", "editor", c.ID, "createPet", json.RawMessage(`{"body":{"name":"Rex"}}`))
	out, _ = s.Try(ctx, "o1", "editor", c.ID, "get_pets_petId", json.RawMessage(`{"petId":"404"}`))
	if !out.IsError || !strings.Contains(out.Text, "HTTP 404") {
		t.Errorf("404 not marked as error: %+v", out)
	}
	out, _ = s.Try(ctx, "o1", "editor", c.ID, "get_pets_petId", json.RawMessage(`{}`))
	if !out.IsError || !strings.Contains(out.Text, "missing argument petId") {
		t.Errorf("missing path param: %+v", out)
	}
	if _, err := s.Try(ctx, "o1", "viewer", c.ID, "listPets", nil); !errors.Is(err, identity.ErrForbidden) {
		t.Errorf("viewer ran a tool: %v", err)
	}
	mu.Lock()
	want := []string{
		"GET /v1/pets?limit=2&tag=cat&tag=dog key=s3cret-key-12345 ",
		`POST /v1/pets key=s3cret-key-12345 {"name":"Rex"}`,
		"GET /v1/pets/404 key=s3cret-key-12345 ",
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Errorf("requests:\n%s", strings.Join(seen, "\n"))
	}
	mu.Unlock()

	// Turning a tool off hides it from agents but keeps the secret.
	c, err = s.Update(ctx, "o1", "admin", c.ID, Input{Name: "Pets", Spec: "", Config: c.Config, Off: []string{"createPet"}})
	if err != nil || !c.HasSecret {
		t.Fatalf("update: %v %+v", err, c)
	}
	bound, _ := s.Bind(ctx, "o1", []Ref{{Connector: c.ID}, {Connector: Builtin, Tools: []string{"calculator"}}, {Connector: "gone"}})
	if len(bound) != 3 || bound[0].Name != "listPets" || bound[2].Name != "calculator" {
		names := []string{}
		for _, b := range bound {
			names = append(names, b.Name)
		}
		t.Errorf("bound: %v", names)
	}
	list, _ := s.List(ctx, "o1", "viewer")
	if len(list) != 2 || list[0].ID != Builtin || !list[1].Tools[1].Off {
		t.Errorf("list: %+v", list)
	}

	// A wrong key is caught when the API answers 401 at call time.
	bad := "wrong-key-000000"
	c, err = s.Update(ctx, "o1", "admin", c.ID, Input{Name: "Pets", Config: c.Config, Secret: &bad})
	if err != nil {
		t.Fatal(err)
	}
	out, _ = s.Try(ctx, "o1", "editor", c.ID, "listPets", nil)
	if !out.IsError || !strings.Contains(out.Text, "401") {
		t.Errorf("wrong key: %+v", out)
	}
	if err := s.Delete(ctx, "o1", "admin", c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "o1", "viewer", c.ID); !errors.Is(err, identity.ErrNotFound) {
		t.Errorf("deleted connector still there: %v", err)
	}
}

// mcpServer is a small MCP server speaking streamable HTTP. Tool calls are
// answered as event streams, everything else as JSON.
type mcpServer struct {
	sessions sync.Map
	inits    atomic.Int32
	token    string
}

func (m *mcpServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if m.token != "" && r.Header.Get("Authorization") != "Bearer "+m.token {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="x"`)
		w.WriteHeader(401)
		return
	}
	switch r.Method {
	case http.MethodDelete:
		m.sessions.Delete(r.Header.Get("Mcp-Session-Id"))
		return
	case http.MethodPost:
	default:
		w.WriteHeader(405)
		return
	}
	var msg rpcMessage
	json.NewDecoder(r.Body).Decode(&msg)
	if msg.Method == "initialize" {
		id := fmt.Sprintf("s%d", m.inits.Add(1))
		m.sessions.Store(id, true)
		w.Header().Set("Mcp-Session-Id", id)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"t","version":"1"}}}`, msg.ID)
		return
	}
	if _, ok := m.sessions.Load(r.Header.Get("Mcp-Session-Id")); !ok {
		w.WriteHeader(404)
		return
	}
	if r.Header.Get("MCP-Protocol-Version") != "2025-06-18" {
		w.WriteHeader(400)
		return
	}
	if len(msg.ID) == 0 {
		w.WriteHeader(202)
		return
	}
	switch msg.Method {
	case "tools/list":
		var p struct{ Cursor string }
		json.Unmarshal(msg.Params, &p)
		w.Header().Set("Content-Type", "application/json")
		if p.Cursor == "" {
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"weather","description":"Weather in a city","inputSchema":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]},"annotations":{"readOnlyHint":true}}],"nextCursor":"p2"}}`, msg.ID)
		} else {
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"fail","description":"Always fails"}]}}`, msg.ID)
		}
	case "tools/call":
		var p struct {
			Name      string
			Arguments map[string]string
		}
		json.Unmarshal(msg.Params, &p)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{}}\n\n")
		if p.Name == "fail" {
			fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"city service down\"}],\"isError\":true}}\n\n", msg.ID)
			return
		}
		fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"%s: +3°C\"},{\"type\":\"image\",\"mimeType\":\"image/png\",\"data\":\"AA==\"}]}}\n\n", msg.ID, p.Arguments["city"])
	default:
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"no method"}}`, msg.ID)
	}
}

func TestMCPStreamable(t *testing.T) {
	s, _ := setup(t, true)
	ctx := context.Background()
	m := &mcpServer{token: "tok-abcdefghijkl"}
	srv := httptest.NewServer(m)
	defer srv.Close()

	_, err := s.Create(ctx, "o1", "admin", Input{Kind: KindMCP, Name: "Weather", Config: Config{URL: srv.URL}})
	var f *Failure
	if !errors.As(err, &f) || f.Code != "auth_failed" {
		t.Fatalf("want auth_failed, got %v", err)
	}
	tok := m.token
	c, err := s.Create(ctx, "o1", "admin", Input{Kind: KindMCP, Name: "Weather", Config: Config{URL: srv.URL}, Secret: &tok})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Tools) != 2 || !c.Tools[0].ReadOnly || string(c.Tools[1].Schema) != `{"type":"object","properties":{}}` {
		t.Fatalf("tools: %+v", c.Tools)
	}
	out, err := s.Try(ctx, "o1", "editor", c.ID, "weather", json.RawMessage(`{"city":"Самарканд"}`))
	if err != nil || out.Text != "Самарканд: +3°C\n[image image/png]" {
		t.Fatalf("call: %+v %v", out, err)
	}
	out, _ = s.Try(ctx, "o1", "editor", c.ID, "fail", nil)
	if !out.IsError || out.Text != "city service down" {
		t.Errorf("isError: %+v", out)
	}
	// The server forgets the session: the client starts a new one and retries.
	m.sessions.Range(func(k, _ any) bool { m.sessions.Delete(k); return true })
	before := m.inits.Load()
	out, err = s.Try(ctx, "o1", "editor", c.ID, "weather", json.RawMessage(`{"city":"Бухара"}`))
	if err != nil || !strings.HasPrefix(out.Text, "Бухара") || m.inits.Load() != before+1 {
		t.Fatalf("after expiry: %+v %v inits=%d", out, err, m.inits.Load())
	}
	// Sessions are reused: three calls, one handshake.
	before = m.inits.Load()
	for i := 0; i < 3; i++ {
		s.Try(ctx, "o1", "editor", c.ID, "weather", json.RawMessage(`{"city":"Хива"}`))
	}
	if m.inits.Load() != before {
		t.Errorf("sessions not reused: %d new handshakes", m.inits.Load()-before)
	}

	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html>hello</html>")
	}))
	defer plain.Close()
	_, err = s.Create(ctx, "o1", "admin", Input{Kind: KindMCP, Name: "Site", Config: Config{URL: plain.URL}})
	if !errors.As(err, &f) || f.Code != "not_mcp" {
		t.Errorf("want not_mcp, got %v", err)
	}
}

// legacyServer speaks the older HTTP+SSE transport: a GET stream that
// names a POST endpoint and carries every answer.
func legacyServer(t *testing.T) *httptest.Server {
	var mu sync.Mutex
	streams := map[string]chan string{}
	n := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(405)
			return
		}
		mu.Lock()
		n++
		id := fmt.Sprint(n)
		ch := make(chan string, 16)
		streams[id] = ch
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: endpoint\ndata: /messages?session=%s\n\n", id)
		w.(http.Flusher).Flush()
		for {
			select {
			case msg := <-ch:
				fmt.Fprintf(w, "event: message\ndata: %s\n\n", msg)
				w.(http.Flusher).Flush()
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("/messages", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ch := streams[r.URL.Query().Get("session")]
		mu.Unlock()
		if ch == nil {
			w.WriteHeader(404)
			return
		}
		var msg rpcMessage
		json.NewDecoder(r.Body).Decode(&msg)
		w.WriteHeader(202)
		switch msg.Method {
		case "initialize":
			ch <- fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2024-11-05","capabilities":{}}}`, msg.ID)
			ch <- `{"jsonrpc":"2.0","id":"srv-1","method":"ping"}`
		case "tools/list":
			ch <- fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"echo","inputSchema":{"type":"object"}}]}}`, msg.ID)
		case "tools/call":
			ch <- fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":%s}]}}`, msg.ID, msg.Params)
		}
	})
	return httptest.NewServer(mux)
}

func TestMCPLegacySSE(t *testing.T) {
	s, _ := setup(t, true)
	ctx := context.Background()
	srv := legacyServer(t)
	// The event stream stays open until the client lets go of it.
	defer func() { s.Close(); srv.Close() }()
	c, err := s.Create(ctx, "o1", "admin", Input{Kind: KindMCP, Name: "Old", Config: Config{URL: srv.URL + "/sse"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Tools) != 1 || c.Tools[0].Name != "echo" {
		t.Fatalf("tools: %+v", c.Tools)
	}
	out, err := s.Try(ctx, "o1", "editor", c.ID, "echo", json.RawMessage(`{"x":1}`))
	if err != nil || !strings.Contains(out.Text, `"x":1`) {
		t.Fatalf("call: %+v %v", out, err)
	}
}

func TestWebSearch(t *testing.T) {
	s, _ := setup(t, true)
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Subscription-Token") != "brave-key-123456" {
			w.WriteHeader(401)
			return
		}
		fmt.Fprintf(w, `{"web":{"results":[{"title":"Mercury","url":"https://m.example","description":"<strong>Planet</strong> nearest the Sun"}]}}`)
	}))
	defer srv.Close()
	old := braveURL
	braveURL = srv.URL
	defer func() { braveURL = old }()

	bad := "nope-nope-nope-1"
	_, err := s.Create(ctx, "o1", "admin", Input{Kind: KindWebSearch, Name: "Brave", Config: Config{Search: "brave"}, Secret: &bad})
	var f *Failure
	if !errors.As(err, &f) || f.Code != "auth_failed" {
		t.Fatalf("want auth_failed, got %v", err)
	}
	key := "brave-key-123456"
	c, err := s.Create(ctx, "o1", "admin", Input{Kind: KindWebSearch, Name: "Brave", Config: Config{Search: "brave"}, Secret: &key})
	if err != nil {
		t.Fatal(err)
	}
	out, _ := s.Try(ctx, "o1", "editor", c.ID, "web_search", json.RawMessage(`{"query":"mercury"}`))
	if out.Text != "[1] Mercury\nhttps://m.example\nPlanet nearest the Sun" {
		t.Errorf("search: %q", out.Text)
	}
}

func TestToolNames(t *testing.T) {
	for in, want := range map[string]string{"get /pets/{id}": "get_pets_id", "погода": "tool", strings.Repeat("a", 80): strings.Repeat("a", 64)} {
		if got := toolName(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestEgressBlockedFailureHasAMessage(t *testing.T) {
	f := reachFailure(fmt.Errorf("%w: 10.0.0.1", egress.ErrBlocked))
	if f.Code != "egress_blocked" || !strings.Contains(f.Detail, "MERCURY_ALLOW_PRIVATE_EGRESS") || !strings.Contains(f.Detail, "always blocked") {
		t.Fatalf("%+v", f)
	}
}
