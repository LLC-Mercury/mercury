package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"mercury/internal/egress"
	"mercury/internal/events"
	"mercury/internal/identity"
	"mercury/internal/metrics"
	"mercury/internal/notify"
	"mercury/internal/secrets"
	"mercury/internal/store"
	"mercury/internal/studio"
)

const testBotToken = "987654321:AAF-http_test_token_abcdefghijklmn"

// newNotifyEnv is newEnv with notifications: Telegram is a fake Bot API,
// email is not configured.
func newNotifyEnv(t *testing.T) (*env, *[]map[string]any) {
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
	var mu sync.Mutex
	sent := &[]map[string]any{}
	bot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasPrefix(r.URL.Path, "/bot"+testBotToken+"/") {
			w.WriteHeader(401)
			io.WriteString(w, `{"ok":false,"error_code":401,"description":"Unauthorized"}`)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:] {
		case "getMe":
			io.WriteString(w, `{"ok":true,"result":{"id":987654321,"is_bot":true,"username":"orbit_bot"}}`)
		case "getUpdates":
			io.WriteString(w, `{"ok":true,"result":[{"update_id":1,"message":{"chat":{"id":4242,"type":"private","first_name":"Ann"}}}]}`)
		case "sendMessage":
			if body["chat_id"] == "1" {
				w.WriteHeader(400)
				io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`)
				return
			}
			mu.Lock()
			*sent = append(*sent, body)
			mu.Unlock()
			io.WriteString(w, `{"ok":true,"result":{}}`)
		}
	}))
	t.Cleanup(bot.Close)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	d := Deps{
		Log: log, DB: db, Identity: ids, Bus: events.NewBus(64),
		Studio: studio.New(db, kr, ids, egress.NewClient(egress.Options{AllowPrivate: true}), nil), Metrics: metrics.New(),
		SPA: http.NotFoundHandler(), Version: "test", PublicURL: "https://mercury.test", AllowSignup: true,
		Notify: notify.New(db, kr, ids, notify.Options{Client: egress.NewClient(egress.Options{AllowPrivate: true}), TelegramURL: bot.URL, Log: log}),
	}
	srv := httptest.NewServer(New(d))
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	return &env{srv: srv, client: &http.Client{Jar: jar}}, sent
}

// member registers someone and adds them to the orbit with role.
func (e *env) member(t *testing.T, owner, orbit, email, role string) string {
	t.Helper()
	_, inv := e.do(t, "POST", orbit+"/invites", owner, map[string]string{"email": email, "role": role})
	invURL := inv["url"].(string)
	_, b := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": email, "password": "correct horse", "name": role})
	tok := b["access_token"].(string)
	if resp, body := e.do(t, "POST", "/api/v1/invites/"+invURL[strings.LastIndex(invURL, "/")+1:]+"/accept", tok, nil); resp.StatusCode != 200 {
		t.Fatalf("accept: %d %v", resp.StatusCode, body)
	}
	return tok
}

func TestChannelsOverHTTP(t *testing.T) {
	e, sent := newNotifyEnv(t)
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	ann := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", ann, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	ch := orbit + "/channels"
	// Registering and accepting share a small per-IP budget, so the editor
	// is later promoted to admin instead of registering a fourth person.
	viewer := e.member(t, ann, orbit, "vi@example.com", "viewer")
	editor := e.member(t, ann, orbit, "ed@example.com", "editor")

	resp, body := e.do(t, "GET", ch, viewer, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("viewer get: %d %v", resp.StatusCode, body)
	}
	if body["email"].(map[string]any)["configured"] != false || body["telegram"].(map[string]any)["configured"] != false {
		t.Fatalf("channels: %v", body)
	}
	if resp, _ := e.do(t, "GET", ch, "", nil); resp.StatusCode != 401 {
		t.Fatalf("anonymous get: %d", resp.StatusCode)
	}

	for name, tok := range map[string]string{"viewer": viewer, "editor": editor} {
		if resp, _ := e.do(t, "PUT", ch+"/telegram", tok, map[string]string{"token": testBotToken}); resp.StatusCode != 403 {
			t.Errorf("%s put: %d", name, resp.StatusCode)
		}
		if resp, _ := e.do(t, "GET", ch+"/telegram/chats", tok, nil); resp.StatusCode != 403 {
			t.Errorf("%s chats: %d", name, resp.StatusCode)
		}
		if resp, _ := e.do(t, "POST", ch+"/test", tok, map[string]string{"telegram_chat": "4242"}); resp.StatusCode != 403 {
			t.Errorf("%s test: %d", name, resp.StatusCode)
		}
		if resp, _ := e.do(t, "DELETE", ch+"/telegram", tok, nil); resp.StatusCode != 403 {
			t.Errorf("%s delete: %d", name, resp.StatusCode)
		}
	}

	_, me := e.do(t, "GET", "/api/v1/me", editor, nil)
	if resp, body := e.do(t, "PATCH", orbit+"/members/"+me["id"].(string), ann, map[string]string{"role": "admin"}); resp.StatusCode/100 != 2 {
		t.Fatalf("promote: %d %v", resp.StatusCode, body)
	}
	admin := editor
	if resp, body := e.do(t, "PUT", ch+"/telegram", admin, map[string]string{"token": "nope"}); resp.StatusCode != 422 || body["error"].(map[string]any)["field"] != "token" {
		t.Fatalf("malformed token: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "PUT", ch+"/telegram", admin, map[string]string{"token": "987654321:AAF-wrong_test_token_abcdefghijk"}); resp.StatusCode != 422 ||
		body["error"].(map[string]any)["code"] != notify.CodeTelegramBadToken {
		t.Fatalf("wrong token: %d %v", resp.StatusCode, body)
	}
	resp, body = e.do(t, "PUT", ch+"/telegram", admin, map[string]string{"token": testBotToken})
	if resp.StatusCode != 200 || body["bot"] != "@orbit_bot" {
		t.Fatalf("admin put: %d %v", resp.StatusCode, body)
	}
	resp, body = e.do(t, "GET", ch, viewer, nil)
	raw, _ := json.Marshal(body)
	if resp.StatusCode != 200 || body["telegram"].(map[string]any)["bot"] != "@orbit_bot" || strings.Contains(string(raw), "test_token") {
		t.Fatalf("after connect: %s", raw)
	}

	resp, body = e.do(t, "GET", ch+"/telegram/chats", admin, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("chats: %d %v", resp.StatusCode, body)
	}
	if chats := body["data"].([]any); len(chats) != 1 || chats[0].(map[string]any)["id"] != "4242" {
		t.Fatalf("chats: %v", body)
	}

	resp, body = e.do(t, "POST", ch+"/test", admin, map[string]string{"telegram_chat": "4242", "email": "ann@example.com"})
	if resp.StatusCode != 200 {
		t.Fatalf("test: %d %v", resp.StatusCode, body)
	}
	if body["telegram"].(map[string]any)["ok"] != true {
		t.Fatalf("telegram test: %v", body)
	}
	if em := body["email"].(map[string]any); em["ok"] != false || em["code"] != notify.CodeEmailNotConfigured {
		t.Fatalf("email test: %v", body)
	}
	if len(*sent) != 1 || !strings.Contains((*sent)[0]["text"].(string), "проверка") {
		t.Fatalf("sent: %v", *sent)
	}
	resp, body = e.do(t, "POST", ch+"/test", admin, map[string]string{"telegram_chat": "1"})
	if tg := body["telegram"].(map[string]any); resp.StatusCode != 200 || tg["code"] != notify.CodeTelegramChat {
		t.Fatalf("chat not found: %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, "POST", ch+"/test", admin, map[string]string{}); resp.StatusCode != 422 {
		t.Fatalf("empty test: %d", resp.StatusCode)
	}

	// Ten test sends a minute per orbit.
	limited := false
	for i := 0; i < 12; i++ {
		if resp, _ := e.do(t, "POST", ch+"/test", ann, map[string]string{"telegram_chat": "4242"}); resp.StatusCode == 429 {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("test sends are not rate limited")
	}

	if resp, _ := e.do(t, "DELETE", ch+"/telegram", admin, nil); resp.StatusCode != 204 {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if _, body := e.do(t, "GET", ch, viewer, nil); body["telegram"].(map[string]any)["configured"] != false {
		t.Fatalf("after delete: %v", body)
	}
	if resp, _ := e.do(t, "DELETE", ch+"/telegram", admin, nil); resp.StatusCode != 404 {
		t.Fatalf("second delete: %d", resp.StatusCode)
	}
}
