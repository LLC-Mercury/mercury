package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf16"

	"mercury/internal/egress"
	"mercury/internal/identity"
	"mercury/internal/secrets"
	"mercury/internal/store"
)

const goodToken = "123456789:AAH-good_token_abcdefghijklmnopqrstu"

// fakeBot stands in for api.telegram.org.
type fakeBot struct {
	mu      sync.Mutex
	calls   []string // method names
	sent    []map[string]any
	updates string            // getUpdates result
	fail    map[string]string // chat id -> Bot API error JSON
}

func (b *fakeBot) handler(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/bot"), "/")
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	token, method := parts[0], parts[1]
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, method)
	w.Header().Set("Content-Type", "application/json")
	if token != goodToken {
		w.WriteHeader(401)
		io.WriteString(w, `{"ok":false,"error_code":401,"description":"Unauthorized"}`)
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	switch method {
	case "getMe":
		io.WriteString(w, `{"ok":true,"result":{"id":123456789,"is_bot":true,"first_name":"Mercury","username":"mercury_test_bot"}}`)
	case "sendMessage":
		chat, _ := body["chat_id"].(string)
		if e, ok := b.fail[chat]; ok {
			var env struct {
				Code int `json:"error_code"`
			}
			json.Unmarshal([]byte(e), &env)
			w.WriteHeader(env.Code)
			io.WriteString(w, e)
			return
		}
		b.sent = append(b.sent, body)
		io.WriteString(w, `{"ok":true,"result":{"message_id":1}}`)
	case "getUpdates":
		if _, ok := body["offset"]; ok {
			io.WriteString(w, `{"ok":false,"error_code":400,"description":"test: offset must not be sent"}`)
			return
		}
		if _, ok := body["allowed_updates"]; ok {
			io.WriteString(w, `{"ok":false,"error_code":400,"description":"test: allowed_updates must not be sent"}`)
			return
		}
		io.WriteString(w, `{"ok":true,"result":`+b.updates+`}`)
	default:
		w.WriteHeader(404)
		io.WriteString(w, `{"ok":false,"error_code":404,"description":"Not Found"}`)
	}
}

type tgEnv struct {
	s     *Service
	db    *store.DB
	bot   *fakeBot
	orbit string
	owner string
}

type mapRoles struct {
	base  Roles
	extra map[string]string
}

func (m mapRoles) Role(ctx context.Context, orbitID, accountID string) (string, error) {
	if r, ok := m.extra[accountID]; ok {
		return r, nil
	}
	return m.base.Role(ctx, orbitID, accountID)
}

func newTGEnv(t *testing.T) *tgEnv {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "n.db"))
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
	sess, err := ids.Register(ctx, identity.RegisterInput{Email: "ann@example.com", Password: "correct horse", Name: "Ann"}, identity.ClientMeta{})
	if err != nil {
		t.Fatal(err)
	}
	orbits, _ := ids.ListOrbits(ctx, sess.Account.ID)
	bot := &fakeBot{updates: `[]`, fail: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(bot.handler))
	t.Cleanup(srv.Close)
	roles := mapRoles{base: ids, extra: map[string]string{"ed": identity.RoleEditor, "vi": identity.RoleViewer}}
	s := New(db, kr, roles, Options{Client: egress.NewClient(egress.Options{AllowPrivate: true}), TelegramURL: srv.URL + "/"})
	return &tgEnv{s: s, db: db, bot: bot, orbit: orbits[0].ID, owner: sess.Account.ID}
}

func TestTelegramConnectSealsToken(t *testing.T) {
	e := newTGEnv(t)
	ctx := context.Background()

	if _, err := e.s.ConnectTelegram(ctx, e.orbit, e.owner, "not a token"); !isValidation(err) {
		t.Fatalf("malformed token: %v", err)
	}
	if _, err := e.s.ConnectTelegram(ctx, e.orbit, e.owner, "123456789:AAH-wrong_token_abcdefghijklmnopqrs"); code(err) != CodeTelegramBadToken {
		t.Fatalf("wrong token: %v", err)
	} else if strings.Contains(err.Error(), "wrong_token") {
		t.Fatalf("token in the error: %v", err)
	}
	if _, err := e.s.ConnectTelegram(ctx, e.orbit, "ed", goodToken); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("editor connect: %v", err)
	}
	bot, err := e.s.ConnectTelegram(ctx, e.orbit, e.owner, " "+goodToken+" ")
	if err != nil || bot != "@mercury_test_bot" {
		t.Fatalf("connect: %q %v", bot, err)
	}

	var sealed []byte
	if err := e.db.R.QueryRow(`SELECT telegram_token_sealed FROM orbit_channels WHERE orbit_id = ?`, e.orbit).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if len(sealed) == 0 || bytes.Contains(sealed, []byte("good_token")) {
		t.Fatalf("token stored in the clear: %q", sealed)
	}

	ch, err := e.s.Channels(ctx, e.orbit, "vi")
	if err != nil || !ch.Telegram.Configured || ch.Telegram.Bot != "@mercury_test_bot" || ch.Email.Configured {
		t.Fatalf("channels: %+v %v", ch, err)
	}
	raw, _ := json.Marshal(ch)
	if strings.Contains(string(raw), "good_token") {
		t.Fatalf("token in channels: %s", raw)
	}

	if err := e.s.DisconnectTelegram(ctx, e.orbit, "ed"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("editor disconnect: %v", err)
	}
	if err := e.s.DisconnectTelegram(ctx, e.orbit, e.owner); err != nil {
		t.Fatal(err)
	}
	if ch, _ := e.s.Channels(ctx, e.orbit, e.owner); ch.Telegram.Configured {
		t.Fatal("still configured after disconnect")
	}
	if err := e.s.DisconnectTelegram(ctx, e.orbit, e.owner); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("second disconnect: %v", err)
	}
}

func TestTelegramSend(t *testing.T) {
	e := newTGEnv(t)
	ctx := context.Background()
	m := Message{OrbitID: e.orbit, TelegramChat: "123456", Subject: "Нужно решение", Text: "Посмотрите заявку", Link: "https://m.example.com/w/1"}
	if err := e.s.Send(ctx, m).Telegram; code(err) != CodeTelegramNotSet {
		t.Fatalf("no bot: %v", err)
	}
	if _, err := e.s.ConnectTelegram(ctx, e.orbit, e.owner, goodToken); err != nil {
		t.Fatal(err)
	}

	if res := e.s.Send(ctx, m); res.Telegram != nil || res.Email != nil {
		t.Fatalf("send: %+v", res)
	}
	m.Link = "http://localhost:8080/w/2"
	m.TelegramChat = "@team_channel"
	if err := e.s.Send(ctx, m).Telegram; err != nil {
		t.Fatal(err)
	}
	if len(e.bot.sent) != 2 {
		t.Fatalf("sent %d", len(e.bot.sent))
	}
	https, http := e.bot.sent[0], e.bot.sent[1]
	if https["chat_id"] != "123456" || https["disable_web_page_preview"] != true {
		t.Fatalf("https message: %v", https)
	}
	kb, _ := json.Marshal(https["reply_markup"])
	if string(kb) != `{"inline_keyboard":[[{"text":"Открыть","url":"https://m.example.com/w/1"}]]}` {
		t.Fatalf("button: %s", kb)
	}
	if text := https["text"].(string); text != "Нужно решение\n\nПосмотрите заявку\n\n— Mercury" {
		t.Fatalf("https text: %q", text)
	}
	if _, ok := http["reply_markup"]; ok {
		t.Fatalf("an http link must not be a button: %v", http)
	}
	if text := http["text"].(string); !strings.Contains(text, "http://localhost:8080/w/2") {
		t.Fatalf("http link not in the text: %q", text)
	}

	if err := e.s.Send(ctx, Message{OrbitID: e.orbit, TelegramChat: "123; DROP", Text: "x"}).Telegram; code(err) != CodeInvalid {
		t.Fatalf("bad chat id: %v", err)
	}
}

func TestTelegramErrors(t *testing.T) {
	e := newTGEnv(t)
	ctx := context.Background()
	if _, err := e.s.ConnectTelegram(ctx, e.orbit, e.owner, goodToken); err != nil {
		t.Fatal(err)
	}
	e.bot.fail = map[string]string{
		"1": `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`,
		"2": `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`,
		"3": `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 17","parameters":{"retry_after":17}}`,
		"4": `{"ok":false,"error_code":400,"description":"Bad Request: message text is empty"}`,
	}
	want := map[string]string{"1": CodeTelegramChat, "2": CodeTelegramBlocked, "3": CodeTelegramRateLimited, "4": CodeTelegramError}
	for chat, c := range want {
		err := e.s.Send(ctx, Message{OrbitID: e.orbit, TelegramChat: chat, Text: "x"}).Telegram
		if code(err) != c {
			t.Errorf("chat %s: want %s, got %v", chat, c, err)
		}
		if err != nil && strings.Contains(err.Error(), goodToken) {
			t.Errorf("token in the error: %v", err)
		}
	}
	err := e.s.Send(ctx, Message{OrbitID: e.orbit, TelegramChat: "1", Text: "x"}).Telegram
	if !strings.Contains(err.Error(), "/start") {
		t.Errorf("chat not found should say to send /start: %v", err)
	}
	var te *Error
	if errors.As(e.s.Send(ctx, Message{OrbitID: e.orbit, TelegramChat: "3", Text: "x"}).Telegram, &te); te == nil || te.RetryAfter.Seconds() != 17 {
		t.Errorf("retry after: %+v", te)
	}

	// Unreachable: the error must not carry the URL, which holds the token.
	e.s.telegram = "http://127.0.0.1:1"
	err = e.s.Send(ctx, Message{OrbitID: e.orbit, TelegramChat: "5", Text: "x"}).Telegram
	if code(err) != CodeTelegramUnreachable || strings.Contains(err.Error(), "AAH") {
		t.Fatalf("unreachable: %v", err)
	}
	// The strict egress client refuses a Bot API in a private network.
	e.s.client = egress.NewClient(egress.Options{})
	err = e.s.Send(ctx, Message{OrbitID: e.orbit, TelegramChat: "5", Text: "x"}).Telegram
	if code(err) != CodeTelegramUnreachable || !strings.Contains(err.Error(), "private network") {
		t.Fatalf("blocked: %v", err)
	}
}

func TestTelegramRecentChats(t *testing.T) {
	e := newTGEnv(t)
	ctx := context.Background()
	if _, err := e.s.ConnectTelegram(ctx, e.orbit, e.owner, goodToken); err != nil {
		t.Fatal(err)
	}
	e.bot.updates = `[
		{"update_id":1,"message":{"message_id":1,"chat":{"id":111,"type":"private","first_name":"Ann","last_name":"Lee","username":"ann"},"text":"/start"}},
		{"update_id":2,"my_chat_member":{"chat":{"id":-1001234567890,"type":"supergroup","title":"Закупки"}}},
		{"update_id":3,"message":{"message_id":2,"chat":{"id":111,"type":"private","first_name":"Ann","last_name":"Lee"},"text":"hi"}},
		{"update_id":4,"channel_post":{"message_id":3,"chat":{"id":-1009,"type":"channel","title":"News","username":"news_ch"}}},
		{"update_id":5,"poll":{"id":"x"}}
	]`
	chats, err := e.s.Chats(ctx, e.orbit, e.owner)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(chats)
	wantJSON := `[{"id":"-1009","title":"News","type":"channel","username":"news_ch"},{"id":"111","title":"Ann Lee","type":"private"},{"id":"-1001234567890","title":"Закупки","type":"supergroup"}]`
	if string(got) != wantJSON {
		t.Fatalf("chats:\n%s\nwant\n%s", got, wantJSON)
	}
	// A second call sees the same updates: nothing was confirmed.
	again, err := e.s.RecentChats(ctx, e.orbit)
	if err != nil || len(again) != 3 {
		t.Fatalf("second call: %v %v", again, err)
	}
	if _, err := e.s.Chats(ctx, e.orbit, "ed"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("editor chats: %v", err)
	}
}

func TestTelegramTextLimit(t *testing.T) {
	long := strings.Repeat("ж", 3000) + strings.Repeat("😀", 1000) // 3000 + 2000 UTF-16 units
	m := Message{Subject: "Тема", Text: long, Link: "http://x.example/a", Button: "Открыть"}
	text := telegramText(m, false)
	if n := len(utf16.Encode([]rune(text))); n > telegramMax {
		t.Fatalf("text is %d UTF-16 units", n)
	}
	if !strings.HasPrefix(text, "Тема\n\n") || !strings.HasSuffix(text, "http://x.example/a\n\n— Mercury") || !strings.Contains(text, "…") {
		t.Fatalf("layout: %q … %q", text[:40], text[len(text)-60:])
	}
	if strings.ContainsRune(text, '�') {
		t.Fatal("a rune was cut in half")
	}
}

func isValidation(err error) bool {
	var ve *identity.ValidationError
	return errors.As(err, &ve)
}
