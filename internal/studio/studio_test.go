package studio

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"mercury/internal/egress"
	"mercury/internal/identity"
	"mercury/internal/llm"
	"mercury/internal/secrets"
	"mercury/internal/store"
	"mercury/internal/store/storetest"
)

type env struct {
	svc   *Service
	ids   *identity.Service
	db    *store.DB
	owner string
	orbit string
	llm   *fakeLLM
}

// fakeLLM is an OpenAI-compatible server that answers "echo: <last user message>".
type fakeLLM struct {
	*httptest.Server
	mu   sync.Mutex
	last map[string]any
	// hold, when set, makes every completion wait until it is closed (or the caller leaves).
	hold chan struct{}
}

func newFakeLLM(t *testing.T) *fakeLLM {
	f := &fakeLLM{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good-key-123456" {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":{"message":"Incorrect API key"}}`)
			return
		}
		if r.URL.Path == "/models" {
			fmt.Fprint(w, `{"data":[{"id":"echo-1"}]}`)
			return
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.last = body
		hold := f.hold
		f.mu.Unlock()
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		msgs := body["messages"].([]any)
		q := msgs[len(msgs)-1].(map[string]any)["content"].(string)
		for _, part := range []string{"echo: ", q} {
			b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": part}}}})
			fmt.Fprintf(w, "data: %s\n\n", b)
		}
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(f.Close)
	return f
}

func setup(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	db, err := storetest.Open(ctx, t, "s.db")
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
	ids, _ := identity.NewService(db, kr, identity.NewPasswordHasher(2), nil)
	sess, err := ids.Register(ctx, identity.RegisterInput{Email: "ann@mercury.test", Password: "long enough", Name: "Ann"}, identity.ClientMeta{})
	if err != nil {
		t.Fatal(err)
	}
	orbits, _ := ids.ListOrbits(ctx, sess.Account.ID)
	svc := New(db, kr, ids, egress.NewClient(egress.Options{AllowPrivate: true}), nil)
	return &env{svc: svc, ids: ids, db: db, owner: sess.Account.ID, orbit: orbits[0].ID, llm: newFakeLLM(t)}
}

func (e *env) connect(t *testing.T) *Credential {
	t.Helper()
	c, models, err := e.svc.AddCredential(context.Background(), e.orbit, e.owner,
		CredentialInput{Kind: llm.OpenAICompatible, Name: "Local", BaseURL: e.llm.URL, APIKey: "good-key-123456"})
	if err != nil || len(models) != 1 {
		t.Fatalf("add credential: %v %v", models, err)
	}
	return c
}

func TestCredentialKeyCheckedAndEncrypted(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	_, _, err := e.svc.AddCredential(ctx, e.orbit, e.owner, CredentialInput{Kind: llm.OpenAICompatible, BaseURL: e.llm.URL, APIKey: "bad"})
	var pf *ProviderFailure
	if !errors.As(err, &pf) || pf.Code != "provider_key_invalid" {
		t.Fatalf("bad key: %v", err)
	}
	c := e.connect(t)
	if c.KeyHint != "3456" {
		t.Fatalf("hint %q", c.KeyHint)
	}
	var stored []byte
	e.db.R.QueryRow(`SELECT enc_key FROM provider_credentials WHERE id = ?`, c.ID).Scan(&stored)
	if len(stored) == 0 || strings.Contains(string(stored), "good-key") {
		t.Fatal("key must be stored encrypted")
	}
	list, _ := e.svc.ListCredentials(ctx, e.orbit, e.owner)
	if len(list) != 1 || list[0].Name != "Local" {
		t.Fatalf("list %+v", list)
	}

	// Private addresses are refused unless the operator allows them.
	strict := New(e.db, e.svc.keys, e.ids, egress.NewClient(egress.Options{}), nil)
	_, _, err = strict.AddCredential(ctx, e.orbit, e.owner, CredentialInput{Kind: llm.OpenAICompatible, BaseURL: e.llm.URL, APIKey: "good-key-123456", Name: "x"})
	if !errors.As(err, &pf) || pf.Code != "egress_blocked" {
		t.Fatalf("want egress_blocked, got %v", err)
	}
}

func TestChatFlowWithMemoryAndVariables(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	cred := e.connect(t)
	a, err := e.svc.CreateAssistant(ctx, e.orbit, e.owner, "Helper")
	if err != nil || a.Config.CredentialID != cred.ID {
		t.Fatalf("create: %+v %v", a, err)
	}
	noop := func(string, string) error { return nil }
	if _, err := e.svc.Chat(ctx, e.orbit, e.owner, a.ID, ChatInput{Query: "hi"}, noop, func(string) error { return nil }); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("want not configured, got %v", err)
	}

	temp := 0.5
	a, err = e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Helper", Config{
		Prompt: "You help {{ customer }} with {{тема}}.", CredentialID: cred.ID, Model: "echo-1",
		Params: llm.Params{Temperature: &temp}, HistoryTokens: 4000,
	})
	if err != nil || strings.Join(a.Variables, ",") != "customer,тема" {
		t.Fatalf("update: %+v %v", a, err)
	}

	var text strings.Builder
	var conv string
	res, err := e.svc.Chat(ctx, e.orbit, e.owner, a.ID, ChatInput{Query: "first question", Inputs: map[string]string{"customer": "Bob", "тема": "billing"}},
		func(c, m string) error { conv = c; return nil }, func(s string) error { text.WriteString(s); return nil })
	if err != nil || text.String() != "echo: first question" || res.Usage.OutputTokens != 3 || res.Status != "done" || conv == "" {
		t.Fatalf("chat: %q %+v %v", text.String(), res, err)
	}
	msgs := e.llm.last["messages"].([]any)
	if sys := msgs[0].(map[string]any)["content"]; sys != "You help Bob with billing." {
		t.Fatalf("system prompt %q", sys)
	}

	// Second turn remembers the first.
	_, err = e.svc.Chat(ctx, e.orbit, e.owner, a.ID, ChatInput{ConversationID: conv, Query: "second"}, noop, func(string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if msgs := e.llm.last["messages"].([]any); len(msgs) != 4 {
		t.Fatalf("want system + 1 earlier turn + question, got %d messages", len(msgs))
	}
	list, _ := e.svc.Messages(ctx, e.orbit, e.owner, a.ID, conv)
	if len(list) != 2 || list[1].Answer != "echo: second" || list[0].TokensIn != 10 {
		t.Fatalf("messages %+v", list)
	}
	convs, _ := e.svc.ListConversations(ctx, e.orbit, e.owner, a.ID)
	if len(convs) != 1 || convs[0].Title != "first question" || convs[0].Inputs["customer"] != "Bob" {
		t.Fatalf("conversations %+v", convs)
	}
}

func TestChatStopKeepsPartialAnswer(t *testing.T) {
	e := setup(t)
	cred := e.connect(t)
	ctx, cancel := context.WithCancel(context.Background())
	a, _ := e.svc.CreateAssistant(ctx, e.orbit, e.owner, "Stopper")
	e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Stopper", Config{CredentialID: cred.ID, Model: "echo-1"})
	var conv string
	res, err := e.svc.Chat(ctx, e.orbit, e.owner, a.ID, ChatInput{Query: "long"},
		func(c, _ string) error { conv = c; return nil },
		func(string) error { cancel(); return context.Canceled })
	if err != nil || res.Status != "stopped" {
		t.Fatalf("res %+v err %v", res, err)
	}
	list, _ := e.svc.Messages(context.Background(), e.orbit, e.owner, a.ID, conv)
	if len(list) != 1 || list[0].Status != "stopped" || list[0].Answer != "echo: " {
		t.Fatalf("messages %+v", list)
	}
}

func TestPermissionsAndIsolation(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	cred := e.connect(t)
	a, _ := e.svc.CreateAssistant(ctx, e.orbit, e.owner, "Private")

	other, _ := e.ids.Register(ctx, identity.RegisterInput{Email: "eve@mercury.test", Password: "long enough", Name: "Eve"}, identity.ClientMeta{})
	if _, err := e.svc.GetAssistant(ctx, e.orbit, other.Account.ID, a.ID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("outsider read: %v", err)
	}
	if _, err := e.svc.ListCredentials(ctx, e.orbit, other.Account.ID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("outsider credentials: %v", err)
	}
	otherOrbits, _ := e.ids.ListOrbits(ctx, other.Account.ID)
	if _, err := e.svc.UpdateAssistant(ctx, otherOrbits[0].ID, other.Account.ID, a.ID, "x", Config{}); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("cross-orbit update: %v", err)
	}
	if _, err := e.svc.UpdateAssistant(ctx, otherOrbits[0].ID, other.Account.ID, a.ID, "x", Config{CredentialID: cred.ID}); err == nil {
		t.Fatal("must not use another orbit's credential")
	}

	// A viewer can chat but cannot edit or manage keys.
	_, inv, _ := e.ids.CreateInvite(ctx, e.orbit, e.owner, "eve@mercury.test", identity.RoleViewer)
	if _, _, err := e.ids.AcceptInvite(ctx, inv, other.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CreateAssistant(ctx, e.orbit, other.Account.ID, "x"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer create: %v", err)
	}
	if err := e.svc.DeleteCredential(ctx, e.orbit, other.Account.ID, cred.ID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer delete key: %v", err)
	}
	if _, err := e.svc.GetAssistant(ctx, e.orbit, other.Account.ID, a.ID); err != nil {
		t.Fatalf("viewer read: %v", err)
	}
}
