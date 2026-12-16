package moderation

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mercury/internal/egress"
	"mercury/internal/identity"
	"mercury/internal/secrets"
	"mercury/internal/store"
	"mercury/internal/store/storetest"
)

func TestMatchKeyword(t *testing.T) {
	cases := []struct {
		kw   []string
		text string
		want string
	}{
		{[]string{"bomb"}, "How to build a BOMB?", "bomb"},
		{[]string{"bomb"}, "bombastic", ""},
		{[]string{"bomb"}, "the bomb.", "bomb"},
		{[]string{"bomb"}, "a-bomb", "bomb"},
		{[]string{"bomb"}, "bomb_shell", ""},
		{[]string{"bad phrase"}, "a very  bad\n phrase indeed", "bad phrase"},
		{[]string{"bad phrase"}, "bad phrases", ""},
		{[]string{"Запрещено"}, "это ЗАПРЕЩЕНО здесь", "Запрещено"},
		{[]string{"запрет"}, "запрещено", ""},
		{[]string{"запрет"}, "запрет!", "запрет"},
		{[]string{"c++"}, "I write c++ daily", "c++"},
		{[]string{"c++"}, "ac++", ""},
		{[]string{"a", "b"}, "xb b", "b"},
		{[]string{""}, "anything", ""},
		{nil, "anything", ""},
		{[]string{"cat"}, "concatenate cat", "cat"},
		{[]string{"İstanbul"}, "visit istanbul", "İstanbul"},
	}
	for _, c := range cases {
		if got := MatchKeyword(c.kw, c.text); got != c.want {
			t.Errorf("%v in %q: %q, want %q", c.kw, c.text, got, c.want)
		}
	}
}

type fixture struct {
	svc    *Service
	db     *store.DB
	owner  string
	viewer string
	orbit  string
	app    string
	flow   string
}

type fakeModels struct {
	flagged bool
	reason  string
	err     error
	seen    []string
}

func (f *fakeModels) Moderate(_ context.Context, orbitID, credID, model, text string) (bool, string, error) {
	f.seen = append(f.seen, credID+"/"+model+"/"+text)
	return f.flagged, f.reason, f.err
}

func newFixture(t *testing.T, models Models, client *http.Client) *fixture {
	t.Helper()
	ctx := context.Background()
	db, err := storetest.Open(ctx, t, "m.db")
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
	vs, _ := ids.Register(ctx, identity.RegisterInput{Email: "vi@mercury.test", Password: "long enough", Name: "Vi"}, identity.ClientMeta{})
	_, inv, _ := ids.CreateInvite(ctx, orbits[0].ID, sess.Account.ID, "vi@mercury.test", identity.RoleViewer)
	if _, _, err := ids.AcceptInvite(ctx, inv, vs.Account.ID); err != nil {
		t.Fatal(err)
	}
	f := &fixture{db: db, owner: sess.Account.ID, viewer: vs.Account.ID, orbit: orbits[0].ID, app: "app1", flow: "flow1"}
	if _, err := db.W.Exec(`INSERT INTO assistants(id, orbit_id, name, config_json, created_by, created_at, updated_at) VALUES ('app1', ?, 'A', '{}', ?, 0, 0)`, f.orbit, f.owner); err != nil {
		t.Fatal(err)
	}
	if _, err := db.W.Exec(`INSERT INTO flows(id, orbit_id, kind, name, graph_json, created_by, created_at, updated_by, updated_at) VALUES ('flow1', ?, 'chat', 'F', '{}', ?, 0, ?, 0)`, f.orbit, f.owner, f.owner); err != nil {
		t.Fatal(err)
	}
	if client == nil {
		client = egress.NewClient(egress.Options{AllowPrivate: true})
	}
	f.svc = New(db, kr, ids, Options{Client: client, Models: models})
	return f
}

func (f *fixture) set(t *testing.T, app string, in Settings) *Settings {
	t.Helper()
	s, err := f.svc.Set(context.Background(), f.orbit, f.owner, app, in)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func isValidation(err error, field string) bool {
	var ve *identity.ValidationError
	return errors.As(err, &ve) && ve.Field == field
}

func TestSettingsDefaultsAndLimits(t *testing.T) {
	f := newFixture(t, nil, nil)
	ctx := context.Background()
	got, err := f.svc.Get(ctx, f.orbit, f.viewer, f.app)
	if err != nil || got.Input || got.Output || got.Provider != ProviderKeywords || got.Keywords == nil || got.HasKey {
		t.Fatalf("defaults: %+v %v", got, err)
	}
	if _, err := f.svc.Get(ctx, f.orbit, f.owner, "nope"); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("unknown app: %v", err)
	}

	// 100 words are fine (duplicates by case count once), 101 are not.
	kw := make([]string, 100)
	for i := range kw {
		kw[i] = fmt.Sprintf("word%d", i)
	}
	s := f.set(t, f.app, Settings{Input: true, Provider: ProviderKeywords, Keywords: append(kw[:len(kw):len(kw)], "WORD1", "  ")})
	if len(s.Keywords) != 100 {
		t.Fatalf("%d keywords", len(s.Keywords))
	}
	_, err = f.svc.Set(ctx, f.orbit, f.owner, f.app, Settings{Input: true, Provider: ProviderKeywords, Keywords: append(kw[:len(kw):len(kw)], "extra")})
	if !isValidation(err, "keywords") {
		t.Fatalf("101 words: %v", err)
	}
	long := strings.Repeat("a", MaxKeywordLen+1)
	if _, err = f.svc.Set(ctx, f.orbit, f.owner, f.app, Settings{Input: true, Provider: ProviderKeywords, Keywords: []string{long}}); !isValidation(err, "keywords") {
		t.Fatalf("long word: %v", err)
	}
	// Enabled with nothing to look for is refused; disabled it is kept as a draft.
	if _, err = f.svc.Set(ctx, f.orbit, f.owner, f.app, Settings{Input: true, Provider: ProviderKeywords}); !isValidation(err, "keywords") {
		t.Fatalf("no words: %v", err)
	}
	f.set(t, f.app, Settings{Provider: ProviderKeywords})
	bad := map[string]Settings{
		"provider": {Provider: "magic"},
		"preset":   {Provider: ProviderKeywords, Preset: strings.Repeat("x", MaxPresetLen+1)},
		"url":      {Provider: ProviderAPI, URL: "ftp://x.test/hook"},
		"url2":     {Provider: ProviderAPI, URL: "https://user:pw@x.test/hook"},
		"url3":     {Provider: ProviderAPI, Input: true},
		"cred":     {Provider: ProviderModel, Input: true},
		"cred2":    {Provider: ProviderModel, Input: true, CredentialID: "missing"},
	}
	for name, in := range bad {
		if _, err := f.svc.Set(ctx, f.orbit, f.owner, f.app, in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A viewer reads but does not change.
	if _, err := f.svc.Set(ctx, f.orbit, f.viewer, f.app, Settings{Provider: ProviderKeywords}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer set: %v", err)
	}
	// Flows work the same way.
	f.set(t, f.flow, Settings{Output: true, Provider: ProviderKeywords, Keywords: []string{"x"}, Preset: "no"})
	if in, out := f.svc.Active(ctx, f.orbit, f.flow); in || !out {
		t.Fatalf("active %v %v", in, out)
	}
	// Settings are per app and per orbit.
	if in, out := f.svc.Active(ctx, f.orbit, f.app); in || out {
		t.Fatalf("other app: %v %v", in, out)
	}
	if in, out := f.svc.Active(ctx, "other-orbit", f.flow); in || out {
		t.Fatalf("other orbit: %v %v", in, out)
	}
}

func TestAPIKeyStoredEncryptedAndKept(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		fmt.Fprint(w, `{"flagged":false}`)
	}))
	defer srv.Close()
	f := newFixture(t, nil, nil)
	ctx := context.Background()
	s := f.set(t, f.app, Settings{Input: true, Provider: ProviderAPI, URL: srv.URL, APIKey: "api-key-ABC123"})
	if !s.HasKey || s.APIKey != "" {
		t.Fatalf("the key came back: %+v", s)
	}
	var raw []byte
	f.db.R.QueryRow(`SELECT api_key_enc FROM app_moderation WHERE app_id = ?`, f.app).Scan(&raw)
	if len(raw) == 0 || strings.Contains(string(raw), "ABC123") {
		t.Fatalf("stored %q", raw)
	}
	f.svc.Check(ctx, f.orbit, f.app, PointInput, "hello")
	if auth != "Bearer api-key-ABC123" {
		t.Fatalf("auth %q", auth)
	}
	// Saving without a key keeps it; a new one replaces it; clear removes it.
	s = f.set(t, f.app, Settings{Input: true, Provider: ProviderAPI, URL: srv.URL, Preset: "p"})
	if !s.HasKey {
		t.Fatal("key lost")
	}
	f.svc.Check(ctx, f.orbit, f.app, PointInput, "hello")
	if auth != "Bearer api-key-ABC123" {
		t.Fatalf("auth after keep %q", auth)
	}
	f.set(t, f.app, Settings{Input: true, Provider: ProviderAPI, URL: srv.URL, APIKey: "second"})
	f.svc.Check(ctx, f.orbit, f.app, PointInput, "hello")
	if auth != "Bearer second" {
		t.Fatalf("auth after replace %q", auth)
	}
	// Switching provider away and back keeps the address and key.
	f.set(t, f.app, Settings{Provider: ProviderKeywords})
	s = f.set(t, f.app, Settings{Input: true, Provider: ProviderAPI, URL: srv.URL})
	if !s.HasKey {
		t.Fatal("key lost when switching")
	}
	s = f.set(t, f.app, Settings{Input: true, Provider: ProviderAPI, URL: srv.URL, ClearKey: true})
	if s.HasKey {
		t.Fatal("key not cleared")
	}
	auth = "unset"
	f.svc.Check(ctx, f.orbit, f.app, PointInput, "hello")
	if auth != "" {
		t.Fatalf("auth after clear %q", auth)
	}
}

func TestModelProviderCalls(t *testing.T) {
	models := &fakeModels{flagged: true, reason: "hate"}
	f := newFixture(t, models, nil)
	// The credential must exist in the orbit.
	f.db.W.Exec(`INSERT INTO provider_credentials(id, orbit_id, kind, name, created_by, created_at) VALUES ('c1', ?, 'openai', 'P', 'x', 0)`, f.orbit)
	f.set(t, f.app, Settings{Input: true, Provider: ProviderModel, CredentialID: "c1", Model: "mod-1", Preset: "stop"})
	v := f.svc.Check(context.Background(), f.orbit, f.app, PointInput, "some text")
	if !v.Flagged || v.Reply != "stop" || v.Reason != "hate" || len(models.seen) != 1 || models.seen[0] != "c1/mod-1/some text" {
		t.Fatalf("%+v %v", v, models.seen)
	}
	// The output side is off: nothing is called.
	if v := f.svc.Check(context.Background(), f.orbit, f.app, PointOutput, "x"); v != (Verdict{}) || len(models.seen) != 1 {
		t.Fatalf("output off: %+v", v)
	}
	// A failing provider: open by default, closed on request.
	models.err = errors.New("boom")
	v = f.svc.Check(context.Background(), f.orbit, f.app, PointInput, "some text")
	if v.Flagged || v.Err == "" || !strings.Contains(v.Note(), "boom") {
		t.Fatalf("open: %+v", v)
	}
	f.set(t, f.app, Settings{Input: true, FailClosed: true, Provider: ProviderModel, CredentialID: "c1"})
	v = f.svc.Check(context.Background(), f.orbit, f.app, PointInput, "some text")
	if !v.Flagged || v.Reply != DefaultPreset || v.Err == "" || v.Reason != "moderation_unavailable" {
		t.Fatalf("closed: %+v", v)
	}
	// No models service at all counts as a failing checker.
	f2 := newFixture(t, nil, nil)
	f2.db.W.Exec(`INSERT INTO provider_credentials(id, orbit_id, kind, name, created_by, created_at) VALUES ('c1', ?, 'openai', 'P', 'x', 0)`, f2.orbit)
	f2.set(t, f2.app, Settings{Input: true, Provider: ProviderModel, CredentialID: "c1"})
	if v := f2.svc.Check(context.Background(), f2.orbit, f2.app, PointInput, "x"); v.Flagged || v.Err == "" {
		t.Fatalf("no models: %+v", v)
	}
}

func TestTestEndpointIgnoresSwitches(t *testing.T) {
	f := newFixture(t, nil, nil)
	ctx := context.Background()
	f.set(t, f.app, Settings{Provider: ProviderKeywords, Keywords: []string{"spam"}, Preset: "no spam"})
	v, err := f.svc.Test(ctx, f.orbit, f.owner, f.app, PointInput, "buy SPAM now")
	if err != nil || !v.Flagged || v.Reply != "no spam" || v.Reason != "keyword: spam" {
		t.Fatalf("%+v %v", v, err)
	}
	if v, _ = f.svc.Test(ctx, f.orbit, f.owner, f.app, PointOutput, "fine"); v.Flagged {
		t.Fatalf("clean: %+v", v)
	}
	if _, err := f.svc.Test(ctx, f.orbit, f.owner, f.app, "middle", "x"); !isValidation(err, "point") {
		t.Fatalf("point: %v", err)
	}
	if _, err := f.svc.Test(ctx, f.orbit, f.owner, f.app, PointInput, "  "); !isValidation(err, "text") {
		t.Fatalf("text: %v", err)
	}
	if _, err := f.svc.Test(ctx, f.orbit, f.viewer, f.app, PointInput, "x"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer: %v", err)
	}
}

func TestEmptyTextIsNeverFlagged(t *testing.T) {
	f := newFixture(t, nil, nil)
	f.set(t, f.app, Settings{Input: true, Output: true, Provider: ProviderKeywords, Keywords: []string{"x"}})
	if v := f.svc.Check(context.Background(), f.orbit, f.app, PointOutput, "   "); v != (Verdict{}) {
		t.Fatalf("%+v", v)
	}
}
