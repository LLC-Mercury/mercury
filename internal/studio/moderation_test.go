package studio

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"mercury/internal/egress"
	"mercury/internal/identity"
	"mercury/internal/llm"
	"mercury/internal/moderation"
)

// modEnv is a studio env with content moderation switched on.
type modEnv struct {
	*env
	mod  *moderation.Service
	app  *Assistant
	cred *Credential
}

func setupModeration(t *testing.T, client bool) *modEnv {
	t.Helper()
	e := setup(t)
	opts := moderation.Options{Models: e.svc}
	if client {
		opts.Client = egress.NewClient(egress.Options{AllowPrivate: true})
	} else {
		opts.Client = egress.NewClient(egress.Options{}) // the default policy: no private addresses
	}
	mod := moderation.New(e.db, e.svc.keys, e.ids, opts)
	e.svc.SetModerator(mod)
	cred := e.connect(t)
	a, err := e.svc.CreateAssistant(context.Background(), e.orbit, e.owner, "Moderated")
	if err != nil {
		t.Fatal(err)
	}
	a, err = e.svc.UpdateAssistant(context.Background(), e.orbit, e.owner, a.ID, "Moderated", Config{CredentialID: cred.ID, Model: "echo-1"})
	if err != nil {
		t.Fatal(err)
	}
	return &modEnv{env: e, mod: mod, app: a, cred: cred}
}

// chatOnce sends one turn and returns what the end user saw, in pieces.
func (m *modEnv) chatOnce(t *testing.T, query string) (*ChatResult, []string) {
	t.Helper()
	var pieces []string
	res, err := m.svc.Chat(context.Background(), m.orbit, m.owner, m.app.ID, ChatInput{Query: query},
		func(string, string) error { return nil }, func(s string) error { pieces = append(pieces, s); return nil })
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	return res, pieces
}

func (m *modEnv) set(t *testing.T, in moderation.Settings) {
	t.Helper()
	if _, err := m.mod.Set(context.Background(), m.orbit, m.owner, m.app.ID, in); err != nil {
		t.Fatal(err)
	}
}

func (m *modEnv) mark(t *testing.T, messageID string) (moderated, note string) {
	t.Helper()
	if err := m.db.R.QueryRow(`SELECT moderated, moderation_note FROM messages WHERE id = ?`, messageID).Scan(&moderated, &note); err != nil {
		t.Fatal(err)
	}
	return
}

func (m *modEnv) llmCalls() int {
	m.llm.mu.Lock()
	defer m.llm.mu.Unlock()
	if m.llm.last == nil {
		return 0
	}
	return 1
}

func TestModerationKeywordsInput(t *testing.T) {
	m := setupModeration(t, true)
	m.set(t, moderation.Settings{Input: true, Provider: moderation.ProviderKeywords, Keywords: []string{"Forbidden", "bad phrase"}, Preset: "No can do."})

	// A clean question goes through, untouched.
	res, pieces := m.chatOnce(t, "a fine question")
	if res.Moderated != "" || strings.Join(pieces, "") != "echo: a fine question" {
		t.Fatalf("clean: %+v %v", res, pieces)
	}
	// A flagged one never reaches the model: the preset reply is the answer.
	m.llm.mu.Lock()
	m.llm.last = nil
	m.llm.mu.Unlock()
	res, pieces = m.chatOnce(t, "this is FORBIDDEN stuff")
	if res.Moderated != "input" || res.Answer != "No can do." || strings.Join(pieces, "") != "No can do." || res.Status != "done" {
		t.Fatalf("flagged: %+v %v", res, pieces)
	}
	if m.llmCalls() != 0 {
		t.Fatal("a flagged question reached the model")
	}
	if mod, note := m.mark(t, res.MessageID); mod != "input" || !strings.Contains(note, "Forbidden") {
		t.Fatalf("recorded %q %q", mod, note)
	}
	// Whole words only.
	res, _ = m.chatOnce(t, "unforbiddenly said")
	if res.Moderated != "" {
		t.Fatalf("a part of a word was flagged: %+v", res)
	}
	// Output checking is off: the answer is not looked at.
	res, _ = m.chatOnce(t, "say bad phrase")
	if res.Moderated != "input" {
		t.Fatalf("phrase: %+v", res)
	}
	// With the default preset when none is set.
	m.set(t, moderation.Settings{Input: true, Provider: moderation.ProviderKeywords, Keywords: []string{"x"}})
	res, _ = m.chatOnce(t, "an x here")
	if res.Answer != moderation.DefaultPreset {
		t.Fatalf("default preset: %q", res.Answer)
	}
	// Switched off: nothing is checked.
	m.set(t, moderation.Settings{Provider: moderation.ProviderKeywords, Keywords: []string{"x"}})
	if res, _ = m.chatOnce(t, "an x here"); res.Moderated != "" {
		t.Fatalf("off: %+v", res)
	}
}

func TestModerationOutputIsBufferedAndReplaced(t *testing.T) {
	m := setupModeration(t, true)
	m.set(t, moderation.Settings{Output: true, Provider: moderation.ProviderKeywords, Keywords: []string{"poison"}, Preset: "Let's talk about something else."})

	// A clean answer is released in one piece, after the check: the model
	// streamed it in two pieces ("echo: " and the question), the user got one.
	res, pieces := m.chatOnce(t, "tea")
	if res.Moderated != "" || len(pieces) != 1 || pieces[0] != "echo: tea" || res.Answer != "echo: tea" {
		t.Fatalf("clean: %+v %v", res, pieces)
	}
	// A flagged answer is never shown, not even in part.
	res, pieces = m.chatOnce(t, "poison")
	if res.Moderated != "output" || res.Answer != "Let's talk about something else." ||
		len(pieces) != 1 || pieces[0] != res.Answer || strings.Contains(strings.Join(pieces, ""), "poison") {
		t.Fatalf("flagged: %+v %v", res, pieces)
	}
	// What is stored is what the user saw.
	var answer, mod string
	m.db.R.QueryRow(`SELECT answer, moderated FROM messages WHERE id = ?`, res.MessageID).Scan(&answer, &mod)
	if answer != res.Answer || mod != "output" {
		t.Fatalf("stored %q %q", answer, mod)
	}
	// The model was called (the question was fine) and its cost counts.
	if res.Usage.OutputTokens == 0 {
		t.Fatal("usage lost")
	}
}

func TestModerationInputAndOutputTogether(t *testing.T) {
	m := setupModeration(t, true)
	m.set(t, moderation.Settings{Input: true, Output: true, Provider: moderation.ProviderKeywords, Keywords: []string{"alpha", "omega"}})
	if res, _ := m.chatOnce(t, "alpha"); res.Moderated != "input" {
		t.Fatalf("%+v", res)
	}
	// "echo: " plus the question: a question that passes the input check can
	// still not produce an answer that fails the output one only if the model adds words;
	// here the answer repeats the question, so check clean text passes both.
	if res, pieces := m.chatOnce(t, "beta"); res.Moderated != "" || strings.Join(pieces, "") != "echo: beta" {
		t.Fatalf("%+v %v", res, pieces)
	}
}

// apiServer is an external moderation endpoint speaking Mercury's protocol.
type apiServer struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []map[string]string
	auth   []string
	status atomic.Int32
	flag   func(point, text string) (bool, string)
}

func newAPIServer(t *testing.T, flag func(point, text string) (bool, string)) *apiServer {
	a := &apiServer{flag: flag}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		a.mu.Lock()
		a.bodies = append(a.bodies, body)
		a.auth = append(a.auth, r.Header.Get("Authorization"))
		a.mu.Unlock()
		if st := int(a.status.Load()); st != 0 {
			w.WriteHeader(st)
			return
		}
		f, reason := a.flag(body["point"], body["text"])
		json.NewEncoder(w).Encode(map[string]any{"flagged": f, "reason": reason})
	}))
	t.Cleanup(a.Close)
	return a
}

func TestModerationAPIProvider(t *testing.T) {
	m := setupModeration(t, true)
	api := newAPIServer(t, func(point, text string) (bool, string) {
		return strings.Contains(text, "secret plan"), "policy 7"
	})
	m.set(t, moderation.Settings{Input: true, Output: true, Provider: moderation.ProviderAPI, URL: api.URL, APIKey: "bearer-key-xyz", Preset: "Blocked."})

	res, _ := m.chatOnce(t, "tell me the secret plan")
	if res.Moderated != "input" || res.Answer != "Blocked." {
		t.Fatalf("%+v", res)
	}
	if _, note := m.mark(t, res.MessageID); note != "policy 7" {
		t.Fatalf("note %q", note)
	}
	res, pieces := m.chatOnce(t, "hello")
	if res.Moderated != "" || strings.Join(pieces, "") != "echo: hello" {
		t.Fatalf("%+v %v", res, pieces)
	}
	// The protocol: point, text, the app's id; the bearer key.
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.bodies) != 3 {
		t.Fatalf("%d calls: %v", len(api.bodies), api.bodies)
	}
	if b := api.bodies[0]; b["point"] != "input" || b["text"] != "tell me the secret plan" || b["app_id"] != m.app.ID {
		t.Fatalf("first call %v", b)
	}
	if b := api.bodies[2]; b["point"] != "output" || b["text"] != "echo: hello" {
		t.Fatalf("output call %v", b)
	}
	for _, a := range api.auth {
		if a != "Bearer bearer-key-xyz" {
			t.Fatalf("auth %q", a)
		}
	}
	// The key is encrypted at rest and never read back.
	var enc []byte
	m.db.R.QueryRow(`SELECT api_key_enc FROM app_moderation WHERE app_id = ?`, m.app.ID).Scan(&enc)
	if len(enc) == 0 || strings.Contains(string(enc), "bearer-key-xyz") {
		t.Fatal("the key is not encrypted")
	}
}

func TestModerationFailOpenAndClosed(t *testing.T) {
	m := setupModeration(t, true)
	api := newAPIServer(t, func(string, string) (bool, string) { return false, "" })
	api.status.Store(500)
	m.set(t, moderation.Settings{Input: true, Output: true, Provider: moderation.ProviderAPI, URL: api.URL, Preset: "Unavailable."})

	// Open (the default): the turn goes on and the error is recorded.
	res, pieces := m.chatOnce(t, "hi")
	if res.Moderated != "" || strings.Join(pieces, "") != "echo: hi" || res.Status != "done" {
		t.Fatalf("open: %+v %v", res, pieces)
	}
	if mod, note := m.mark(t, res.MessageID); mod != "" || !strings.Contains(note, "input: checker failed") || !strings.Contains(note, "output: checker failed") {
		t.Fatalf("open note: %q %q", mod, note)
	}
	// Closed: the failing checker blocks the question.
	m.set(t, moderation.Settings{Input: true, Output: true, FailClosed: true, Provider: moderation.ProviderAPI, URL: api.URL, Preset: "Unavailable."})
	res, pieces = m.chatOnce(t, "hi")
	if res.Moderated != "input" || res.Answer != "Unavailable." || strings.Join(pieces, "") != "Unavailable." {
		t.Fatalf("closed: %+v %v", res, pieces)
	}
	if _, note := m.mark(t, res.MessageID); !strings.Contains(note, "checker failed") {
		t.Fatalf("closed note %q", note)
	}
	// Closed, input fine (output only): an answer that cannot be checked is replaced.
	m.set(t, moderation.Settings{Output: true, FailClosed: true, Provider: moderation.ProviderAPI, URL: api.URL, Preset: "Unavailable."})
	res, pieces = m.chatOnce(t, "hi")
	if res.Moderated != "output" || res.Answer != "Unavailable." || len(pieces) != 1 || pieces[0] != "Unavailable." {
		t.Fatalf("closed output: %+v %v", res, pieces)
	}
	// A garbled answer is a failure too.
	api.status.Store(0)
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"ok":true}`) }))
	defer bad.Close()
	m.set(t, moderation.Settings{Input: true, Provider: moderation.ProviderAPI, URL: bad.URL})
	res, _ = m.chatOnce(t, "hi")
	if res.Moderated != "" {
		t.Fatalf("garbled, open: %+v", res)
	}
	if _, note := m.mark(t, res.MessageID); !strings.Contains(note, "flagged") {
		t.Fatalf("garbled note %q", note)
	}
}

func TestModerationRespectsEgressRules(t *testing.T) {
	// The default egress policy refuses loopback and private addresses.
	m := setupModeration(t, false)
	api := newAPIServer(t, func(string, string) (bool, string) { return true, "always" })
	m.set(t, moderation.Settings{Input: true, Provider: moderation.ProviderAPI, URL: api.URL})
	res, pieces := m.chatOnce(t, "hello")
	// Fail open: the question went through, the endpoint was never contacted.
	if res.Moderated != "" || strings.Join(pieces, "") != "echo: hello" {
		t.Fatalf("%+v %v", res, pieces)
	}
	api.mu.Lock()
	calls := len(api.bodies)
	api.mu.Unlock()
	if calls != 0 {
		t.Fatalf("the endpoint was called %d times despite the egress policy", calls)
	}
	if _, note := m.mark(t, res.MessageID); !strings.Contains(strings.ToLower(note), "checker failed") {
		t.Fatalf("note %q", note)
	}
	// Failing closed turns it into a refusal.
	m.set(t, moderation.Settings{Input: true, FailClosed: true, Provider: moderation.ProviderAPI, URL: api.URL})
	if res, _ = m.chatOnce(t, "hello"); res.Moderated != "input" {
		t.Fatalf("closed: %+v", res)
	}
	// Test reports the failure to the person configuring it.
	v, err := m.mod.Test(context.Background(), m.orbit, m.owner, m.app.ID, "input", "hello")
	if err != nil || v.Err == "" {
		t.Fatalf("test: %+v %v", v, err)
	}
}

// moderationsServer is an OpenAI-compatible server with a /moderations endpoint.
func moderationsServer(t *testing.T, status int) (*httptest.Server, *[]map[string]any) {
	var mu sync.Mutex
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/moderations" || r.Header.Get("Authorization") != "Bearer mod-key-123456" {
			w.WriteHeader(404)
			return
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		got = append(got, body)
		mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			fmt.Fprint(w, `{"error":{"message":"nope"}}`)
			return
		}
		flagged := strings.Contains(fmt.Sprint(body["input"]), "violence")
		fmt.Fprintf(w, `{"results":[{"flagged":%v,"categories":{"violence":%v,"hate":false,"self-harm":%v}}]}`, flagged, flagged, flagged)
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func TestModerationModelProvider(t *testing.T) {
	m := setupModeration(t, true)
	srv, got := moderationsServer(t, 0)
	// A second credential: the moderation provider (the key check lists /models, so use a server that allows it).
	cred := m.addModerationCredential(t, srv)
	m.set(t, moderation.Settings{Input: true, Output: true, Provider: moderation.ProviderModel, CredentialID: cred.ID, Model: "omni-moderation-latest", Preset: "Not here."})

	res, pieces := m.chatOnce(t, "a calm question")
	if res.Moderated != "" || strings.Join(pieces, "") != "echo: a calm question" {
		t.Fatalf("clean: %+v %v", res, pieces)
	}
	res, _ = m.chatOnce(t, "some violence")
	if res.Moderated != "input" || res.Answer != "Not here." {
		t.Fatalf("flagged: %+v", res)
	}
	if _, note := m.mark(t, res.MessageID); note != "self-harm, violence" {
		t.Fatalf("categories %q", note)
	}
	if first := (*got)[0]; first["model"] != "omni-moderation-latest" || first["input"] != "a calm question" {
		t.Fatalf("request %v", first)
	}
	// The provider fails (400: not retried): open lets the turn through, closed refuses.
	bad, _ := moderationsServer(t, 400)
	badCred := m.addModerationCredential(t, bad)
	m.set(t, moderation.Settings{Input: true, Provider: moderation.ProviderModel, CredentialID: badCred.ID})
	res, _ = m.chatOnce(t, "a calm question")
	if res.Moderated != "" {
		t.Fatalf("open: %+v", res)
	}
	m.set(t, moderation.Settings{Input: true, FailClosed: true, Provider: moderation.ProviderModel, CredentialID: badCred.ID})
	if res, _ = m.chatOnce(t, "a calm question"); res.Moderated != "input" {
		t.Fatalf("closed: %+v", res)
	}
}

var credSeq atomic.Int32

func (m *modEnv) addModerationCredential(t *testing.T, srv *httptest.Server) *Credential {
	t.Helper()
	// Provider keys are checked against /models when added; insert the row through the service
	// with a server that lists models, then point it at the moderation server.
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"data":[{"id":"m"}]}`) }))
	defer ok.Close()
	c, _, err := m.svc.AddCredential(context.Background(), m.orbit, m.owner,
		CredentialInput{Kind: llm.OpenAICompatible, Name: fmt.Sprintf("Moderation %d", credSeq.Add(1)), BaseURL: ok.URL, APIKey: "mod-key-123456"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.db.W.Exec(`UPDATE provider_credentials SET base_url = ? WHERE id = ?`, srv.URL, c.ID); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestModerationPermissions(t *testing.T) {
	m := setupModeration(t, true)
	ctx := context.Background()
	viewer, _ := m.ids.Register(ctx, identity.RegisterInput{Email: "vi@mercury.test", Password: "long enough", Name: "V"}, identity.ClientMeta{})
	_, inv, _ := m.ids.CreateInvite(ctx, m.orbit, m.owner, "vi@mercury.test", identity.RoleViewer)
	if _, _, err := m.ids.AcceptInvite(ctx, inv, viewer.Account.ID); err != nil {
		t.Fatal(err)
	}
	in := moderation.Settings{Input: true, Provider: moderation.ProviderKeywords, Keywords: []string{"x"}}
	if _, err := m.mod.Set(ctx, m.orbit, viewer.Account.ID, m.app.ID, in); err == nil {
		t.Fatal("a viewer changed moderation")
	}
	if _, err := m.mod.Get(ctx, m.orbit, viewer.Account.ID, m.app.ID); err != nil {
		t.Fatalf("a viewer may read: %v", err)
	}
	// Another orbit's member cannot reach the app.
	other, _ := m.ids.Register(ctx, identity.RegisterInput{Email: "ot@mercury.test", Password: "long enough", Name: "O"}, identity.ClientMeta{})
	otherOrbits, _ := m.ids.ListOrbits(ctx, other.Account.ID)
	if _, err := m.mod.Get(ctx, otherOrbits[0].ID, other.Account.ID, m.app.ID); err == nil {
		t.Fatal("cross-orbit read")
	}
	if _, err := m.mod.Set(ctx, otherOrbits[0].ID, other.Account.ID, m.app.ID, in); err == nil {
		t.Fatal("cross-orbit write")
	}
	if _, err := m.mod.Set(ctx, m.orbit, m.owner, "no-such-app", in); err == nil {
		t.Fatal("unknown app")
	}
}
