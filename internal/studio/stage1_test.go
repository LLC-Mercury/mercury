package studio

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"mercury/internal/identity"
	"mercury/internal/llm"
)

func TestLocalOnlyBlocksCloudProviders(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	local := e.connect(t)
	if !local.Local {
		t.Fatal("a provider on 127.0.0.1 is local")
	}
	// A cloud provider connected earlier, before the switch was turned on.
	if _, err := e.db.W.Exec(`INSERT INTO provider_credentials(id, orbit_id, kind, name, base_url, enc_key, key_hint, created_by, created_at)
		VALUES ('cloud', ?, 'openai', 'OpenAI', '', NULL, '', ?, 0)`, e.orbit, e.owner); err != nil {
		t.Fatal(err)
	}
	if list, _ := e.svc.ListCredentials(ctx, e.orbit, e.owner); len(list) != 2 || list[0].Local || !list[1].Local {
		t.Fatalf("list %+v", list)
	}

	if st, err := e.svc.UpdateSettings(ctx, e.orbit, e.owner, Settings{LocalOnly: true}); err != nil || !st.LocalOnly {
		t.Fatalf("set: %+v %v", st, err)
	}
	if _, err := e.svc.provider(ctx, e.orbit, "cloud"); !errors.Is(err, ErrLocalOnly) {
		t.Fatalf("cloud provider used: %v", err)
	}
	if _, err := e.svc.provider(ctx, e.orbit, local.ID); err != nil {
		t.Fatalf("local provider refused: %v", err)
	}
	// Even checking a cloud key would send it out, so connecting one is refused.
	_, _, err := e.svc.AddCredential(ctx, e.orbit, e.owner, CredentialInput{Kind: llm.OpenAI, APIKey: "sk-test-123456789"})
	if !errors.Is(err, ErrLocalOnly) {
		t.Fatalf("add cloud: %v", err)
	}
	a, _ := e.svc.CreateAssistant(ctx, e.orbit, e.owner, "Bot")
	e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Bot", Config{CredentialID: "cloud", Model: "gpt-x"})
	_, err = e.svc.Chat(ctx, e.orbit, e.owner, a.ID, ChatInput{Query: "hi"},
		func(string, string) error { return nil }, func(string) error { return nil })
	if !errors.Is(err, ErrLocalOnly) {
		t.Fatalf("chat: %v", err)
	}

	other, err := e.ids.Register(ctx, identity.RegisterInput{Email: "vic@mercury.test", Password: "long enough", Name: "Vic"}, identity.ClientMeta{})
	if err != nil {
		t.Fatal(err)
	}
	_, inv, _ := e.ids.CreateInvite(ctx, e.orbit, e.owner, "vic@mercury.test", identity.RoleViewer)
	if _, _, err := e.ids.AcceptInvite(ctx, inv, other.Account.ID); err != nil {
		t.Fatal(err)
	}
	viewer := other.Account.ID
	if _, err := e.svc.UpdateSettings(ctx, e.orbit, viewer, Settings{}); err == nil {
		t.Fatal("a viewer cannot change the switch")
	}
	if st, _ := e.svc.GetSettings(ctx, e.orbit, viewer); !st.LocalOnly {
		t.Fatal("viewer reads the switch")
	}
}

func TestProviderOptions(t *testing.T) {
	info, _ := llm.Info(llm.GigaChat)
	got, err := cleanOptions(info, map[string]string{"scope": "", "junk": "x"})
	if err != nil || got["scope"] != "GIGACHAT_API_PERS" || len(got) != 1 {
		t.Fatalf("defaults: %v %v", got, err)
	}
	if _, err := cleanOptions(info, map[string]string{"scope": "ANY"}); err == nil {
		t.Fatal("unknown scope accepted")
	}
	yandex, _ := llm.Info(llm.YandexGPT)
	if _, err := cleanOptions(yandex, nil); err == nil {
		t.Fatal("folder is required")
	}
}

func TestCompareUsesDraftWithAnotherModel(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	cred := e.connect(t)
	a, _ := e.svc.CreateAssistant(ctx, e.orbit, e.owner, "Bot")
	a, _ = e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Bot", Config{Prompt: "Будь краток", HistoryTokens: 1000})
	in, out := 10.0, 40.0
	e.svc.SetPrice(ctx, e.orbit, e.owner, cred.ID, "echo-1", &in, &out)

	var got string
	res, err := e.svc.Compare(ctx, e.orbit, e.owner, a.ID, CompareInput{
		CredentialID: cred.ID, Model: "echo-1", Query: "второй",
		History: []llm.Message{{Role: "assistant", Content: "orphan"}, {Role: "user", Content: "первый"}, {Role: "assistant", Content: "echo: первый"}},
	}, func(string, string) error { return nil }, func(d string) error { got += d; return nil })
	if err != nil || got != "echo: второй" || res.Status != "done" || res.Cost == nil || *res.Cost != 0.00022 {
		t.Fatalf("compare: %q %+v %v", got, res, err)
	}
	msgs := e.llm.last["messages"].([]any)
	if len(msgs) != 4 || msgs[0].(map[string]any)["content"] != "Будь краток" || msgs[1].(map[string]any)["content"] != "первый" {
		t.Fatalf("sent %v", msgs)
	}
	u, _ := e.svc.GetUsage(ctx, e.orbit, e.owner, "")
	if u.Total.Messages != 1 || u.Total.Cost != 0.00022 {
		t.Fatalf("usage %+v", u.Total)
	}
	var convs int
	e.db.R.QueryRow(`SELECT COUNT(*) FROM conversations`).Scan(&convs)
	if convs != 0 {
		t.Fatal("comparison must not create conversations")
	}
	_, err = e.svc.Compare(ctx, e.orbit, e.owner, a.ID, CompareInput{CredentialID: "nope", Model: "echo-1", Query: "x"},
		func(string, string) error { return nil }, func(string) error { return nil })
	var ve *identity.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("unknown provider: %v", err)
	}
}

func TestMissingUsageIsEstimated(t *testing.T) {
	u := fillUsage(llm.Usage{}, "двенадцать слов ответа", "system", "вопрос", []llm.Message{{Role: "user", Content: "раньше"}})
	if u.OutputTokens == 0 || u.InputTokens == 0 {
		t.Fatalf("not estimated: %+v", u)
	}
	if u := fillUsage(llm.Usage{InputTokens: 5, OutputTokens: 2}, "ответ", "", "", nil); u.InputTokens != 5 || u.OutputTokens != 2 {
		t.Fatalf("reported usage changed: %+v", u)
	}
	if u := fillUsage(llm.Usage{}, "", "s", "q", nil); u.InputTokens != 0 {
		t.Fatalf("nothing answered, nothing billed: %+v", u)
	}
}

func TestDefaultModelAndFallback(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	good := e.connect(t)
	if _, err := e.svc.UpdateSettings(ctx, e.orbit, e.owner, Settings{DefaultCredentialID: good.ID, DefaultModel: "echo-1"}); err != nil {
		t.Fatal(err)
	}
	a, _ := e.svc.CreateAssistant(ctx, e.orbit, e.owner, "Bot")
	if a.Config.CredentialID != good.ID || a.Config.Model != "echo-1" {
		t.Fatalf("new assistant did not get the default model: %+v", a.Config)
	}

	// A provider that is down: nothing listens on this port any more.
	down := httptest.NewServer(http.NotFoundHandler())
	downURL := down.URL
	down.Close()
	if _, err := e.db.W.Exec(`INSERT INTO provider_credentials(id, orbit_id, kind, name, base_url, enc_key, key_hint, created_by, created_at)
		VALUES ('down', ?, 'openai_compatible', 'Down', ?, NULL, '', ?, 0)`, e.orbit, downURL, e.owner); err != nil {
		t.Fatal(err)
	}
	a, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Bot",
		Config{CredentialID: "down", Model: "m", FallbackCredentialID: good.ID, FallbackModel: "echo-1"})
	if err != nil {
		t.Fatal(err)
	}
	var got string
	res, err := e.svc.Chat(ctx, e.orbit, e.owner, a.ID, ChatInput{Query: "есть кто?"},
		func(string, string) error { return nil }, func(d string) error { got += d; return nil })
	if err != nil || !res.Fallback || res.Model != "echo-1" || got != "echo: есть кто?" {
		t.Fatalf("fallback: %q %+v %v", got, res, err)
	}
	msgs, _ := e.svc.Messages(ctx, e.orbit, e.owner, a.ID, res.ConversationID)
	if len(msgs) != 1 || msgs[0].Model != "echo-1" || msgs[0].Status != "done" {
		t.Fatalf("stored %+v", msgs)
	}

	// Without a fallback the failure reaches the person.
	e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Bot", Config{CredentialID: "down", Model: "m"})
	_, err = e.svc.Chat(ctx, e.orbit, e.owner, a.ID, ChatInput{Query: "а теперь?"},
		func(string, string) error { return nil }, func(string) error { return nil })
	var pf *ProviderFailure
	if !errors.As(err, &pf) || pf.Code != "provider_unreachable" {
		t.Fatalf("no fallback: %v", err)
	}

	// Disconnecting the default provider clears the default.
	e.svc.DeleteCredential(ctx, e.orbit, e.owner, good.ID)
	if st, _ := e.svc.GetSettings(ctx, e.orbit, e.owner); st.DefaultCredentialID != "" || st.DefaultModel != "" {
		t.Fatalf("settings %+v", st)
	}
}
