package httpapi

import (
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"path/filepath"
	"strings"
	"testing"

	"mercury/internal/jobs"
	"mercury/internal/library"
)

func registerAs(t *testing.T, e *env, email, name string) (token, id string) {
	t.Helper()
	resp, b := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": email, "password": "correct horse", "name": name})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register: %d %v", resp.StatusCode, b)
	}
	return b["access_token"].(string), b["account"].(map[string]any)["id"].(string)
}

func firstOrbit(t *testing.T, e *env, token string) string {
	t.Helper()
	_, list := e.do(t, "GET", "/api/v1/orbits", token, nil)
	return list["data"].([]any)[0].(map[string]any)["id"].(string)
}

func TestOrbitRenameTransferAndDeleteOverHTTP(t *testing.T) {
	e := newEnv(t)
	ann, annID := registerAs(t, e, "ann@example.com", "Ann")
	orbitID := firstOrbit(t, e, ann)
	orbit := "/api/v1/orbits/" + orbitID
	bob := e.member(t, ann, orbit, "bob@example.com", "editor")
	_, me := e.do(t, "GET", "/api/v1/me", bob, nil)
	bobID := me["id"].(string)

	// Rename: an editor may not, the owner may, and the open consoles hear of it.
	sub := e.bus.Subscribe("orbit:"+orbitID, 0)
	defer sub.Close()
	if resp, _ := e.do(t, "PATCH", orbit, bob, map[string]string{"name": "Bob's"}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("editor rename: %d", resp.StatusCode)
	}
	if resp, body := e.do(t, "PATCH", orbit, ann, map[string]string{"name": "   "}); resp.StatusCode != http.StatusUnprocessableEntity || body["error"].(map[string]any)["field"] != "name" {
		t.Fatalf("blank rename: %d %v", resp.StatusCode, body)
	}
	resp, body := e.do(t, "PATCH", orbit, ann, map[string]string{"name": "Штаб"})
	if resp.StatusCode != 200 || body["name"] != "Штаб" {
		t.Fatalf("rename: %d %v", resp.StatusCode, body)
	}
	if ev := <-sub.C; ev.Type != "orbit.updated" || !strings.Contains(string(ev.Data), "Штаб") {
		t.Fatalf("event: %s %s", ev.Type, ev.Data)
	}

	// Members carry their custom role as {id, name}, or null.
	resp, role := e.do(t, "POST", orbit+"/roles", ann, map[string]any{"name": "Аналитик", "base_role": "viewer", "access": map[string]string{"launch": "view"}})
	if resp.StatusCode != 201 {
		t.Fatalf("create role: %d %v", resp.StatusCode, role)
	}
	if resp, _ := e.do(t, "PUT", orbit+"/members/"+bobID+"/role", ann, map[string]string{"role_id": role["id"].(string)}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("assign role: %d", resp.StatusCode)
	}
	_, ml := e.do(t, "GET", orbit+"/members", ann, nil)
	for _, m := range ml["data"].([]any) {
		m := m.(map[string]any)
		cr, _ := m["custom_role"].(map[string]any)
		switch m["account_id"] {
		case bobID:
			if cr == nil || cr["name"] != "Аналитик" || cr["id"] != role["id"] {
				t.Fatalf("bob's custom role: %v", m)
			}
		case annID:
			if cr != nil {
				t.Fatalf("owner has a custom role: %v", m)
			}
		}
	}

	// Transfer: only the owner, only to a member; the old owner can then leave.
	if resp, _ := e.do(t, "POST", orbit+"/owner", bob, map[string]string{"account_id": annID}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-owner transfer: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", orbit+"/owner", ann, map[string]string{"account_id": "nobody"}); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("transfer to a stranger: %d", resp.StatusCode)
	}
	if resp, body := e.do(t, "POST", orbit+"/owner", ann, map[string]string{"account_id": bobID}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("transfer: %d %v", resp.StatusCode, body)
	}
	_, ml = e.do(t, "GET", orbit+"/members", ann, nil)
	roles := map[any]any{}
	for _, m := range ml["data"].([]any) {
		m := m.(map[string]any)
		roles[m["account_id"]] = m["role"]
		if m["account_id"] == bobID && m["custom_role"] != nil {
			t.Fatalf("new owner keeps a custom role: %v", m)
		}
	}
	if roles[bobID] != "owner" || roles[annID] != "admin" {
		t.Fatalf("roles after transfer: %v", roles)
	}
	if resp, _ := e.do(t, "DELETE", orbit, ann, map[string]string{"confirm": "Штаб"}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("old owner deleting: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "DELETE", orbit+"/members/"+annID, ann, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("old owner leaving: %d", resp.StatusCode)
	}

	// Delete: the name must be typed exactly.
	if resp, body := e.do(t, "DELETE", orbit, bob, map[string]string{"confirm": "штаб"}); resp.StatusCode != http.StatusUnprocessableEntity || body["error"].(map[string]any)["field"] != "confirm" {
		t.Fatalf("wrong confirmation: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "DELETE", orbit, bob, map[string]string{"confirm": "Штаб"}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, "GET", orbit, bob, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("orbit after delete: %d", resp.StatusCode)
	}
	// An account may have no orbits at all.
	_, list := e.do(t, "GET", "/api/v1/orbits", ann, nil)
	if data, ok := list["data"].([]any); !ok || len(data) != 0 {
		t.Fatalf("ann's orbits: %v", list)
	}
}

func TestDeleteOrbitRemovesLibraryFiles(t *testing.T) {
	dir := t.TempDir()
	files := filepath.Join(dir, "files")
	e := newEnv(t, func(d *Deps) {
		q := jobs.NewQueue(d.DB, slog.New(slog.DiscardHandler))
		d.Library = library.New(d.DB, d.Identity, d.Studio, q, library.Options{FilesDir: files, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	})
	ann, _ := registerAs(t, e, "ann@example.com", "Ann")
	orbit := "/api/v1/orbits/" + firstOrbit(t, e, ann)
	_, lib := e.do(t, "POST", orbit+"/libraries", ann, map[string]any{"name": "Справка"})
	e.uploadFile(t, orbit+"/libraries/"+lib["id"].(string)+"/documents", ann, "a.txt", "some text to keep")
	count := func() (n int) {
		filepath.WalkDir(files, func(_ string, d fs.DirEntry, _ error) error {
			if d != nil && !d.IsDir() {
				n++
			}
			return nil
		})
		return n
	}
	if count() != 1 {
		t.Fatalf("stored files before: %d", count())
	}
	if resp, body := e.do(t, "DELETE", orbit, ann, map[string]string{"confirm": "Ann"}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: %d %v", resp.StatusCode, body)
	}
	if count() != 0 {
		t.Fatalf("stored files after: %d", count())
	}
}

func TestPasswordChangeOverHTTP(t *testing.T) {
	e := newEnv(t)
	a, _ := registerAs(t, e, "ann@example.com", "Ann")
	// A second browser: its own cookie jar.
	jar, _ := cookiejar.New(nil)
	other := &env{srv: e.srv, client: &http.Client{Jar: jar}, bus: e.bus}
	resp, b := other.do(t, "POST", "/api/v1/auth/login", "", map[string]string{"email": "ann@example.com", "password": "correct horse"})
	if resp.StatusCode != 200 {
		t.Fatalf("login: %d %v", resp.StatusCode, b)
	}

	resp, body := e.do(t, "POST", "/api/v1/me/password", a, map[string]string{"current_password": "nope nope", "new_password": "fresh password"})
	if resp.StatusCode != http.StatusUnprocessableEntity || body["error"].(map[string]any)["reason"] != "wrong" {
		t.Fatalf("wrong current: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "POST", "/api/v1/me/password", a, map[string]string{"current_password": "correct horse", "new_password": "fresh password"}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("change: %d %v", resp.StatusCode, body)
	}
	// The other browser's session is dead; this one lives on.
	if resp, _ := other.do(t, "POST", "/api/v1/auth/refresh", "", map[string]string{}, csrfHeader, other.csrf(t)); resp.StatusCode == 200 {
		t.Fatal("the other session must be revoked")
	}
	_, list := e.do(t, "GET", "/api/v1/me/sessions", a, nil)
	sessions := list["data"].([]any)
	if len(sessions) != 1 || sessions[0].(map[string]any)["current"] != true {
		t.Fatalf("sessions after change: %v", list)
	}
	_, me := e.do(t, "GET", "/api/v1/me", a, nil)
	if me["has_password"] != true {
		t.Fatalf("me: %v", me)
	}
}

func TestPasswordChangeIsRateLimited(t *testing.T) {
	e := newEnv(t)
	a, _ := registerAs(t, e, "ann@example.com", "Ann")
	limited := false
	for i := 0; i < 14 && !limited; i++ {
		resp, _ := e.do(t, "POST", "/api/v1/me/password", a, map[string]string{"current_password": "guess guess", "new_password": "fresh password"})
		limited = resp.StatusCode == http.StatusTooManyRequests
	}
	if !limited {
		t.Fatal("guessing the current password must be rate limited")
	}
}

func TestSessionsOverHTTP(t *testing.T) {
	e := newEnv(t)
	a, _ := registerAs(t, e, "ann@example.com", "Ann")
	var tokens []string
	for i := 0; i < 2; i++ {
		jar, _ := cookiejar.New(nil)
		o := &env{srv: e.srv, client: &http.Client{Jar: jar}, bus: e.bus}
		_, b := o.do(t, "POST", "/api/v1/auth/login", "", map[string]string{"email": "ann@example.com", "password": "correct horse"}, "User-Agent", "Browser/"+string(rune('A'+i)))
		tokens = append(tokens, b["access_token"].(string))
	}
	_, list := e.do(t, "GET", "/api/v1/me/sessions", a, nil)
	data := list["data"].([]any)
	if len(data) != 3 {
		t.Fatalf("sessions: %v", list)
	}
	var mine, theirs string
	for _, s := range data {
		s := s.(map[string]any)
		if s["current"] == true {
			mine = s["id"].(string)
			if s["created_at"] == nil || s["last_used_at"] == nil {
				t.Fatalf("times missing: %v", s)
			}
		} else if theirs == "" {
			theirs = s["id"].(string)
		}
	}
	if mine == "" || theirs == "" {
		t.Fatalf("current flag: %v", data)
	}
	// Seen from the second browser, a different session is the current one.
	_, list2 := e.do(t, "GET", "/api/v1/me/sessions", tokens[0], nil)
	for _, s := range list2["data"].([]any) {
		if s.(map[string]any)["current"] == true && s.(map[string]any)["id"] == mine {
			t.Fatal("current session must follow the token")
		}
	}
	if resp, _ := e.do(t, "DELETE", "/api/v1/me/sessions/"+theirs, a, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke one: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "DELETE", "/api/v1/me/sessions/"+theirs, a, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("revoke it again: %d", resp.StatusCode)
	}
	resp, body := e.do(t, "DELETE", "/api/v1/me/sessions", a, nil)
	if resp.StatusCode != 200 || body["revoked"] != float64(1) {
		t.Fatalf("revoke others: %d %v", resp.StatusCode, body)
	}
	_, list = e.do(t, "GET", "/api/v1/me/sessions", a, nil)
	if data := list["data"].([]any); len(data) != 1 || data[0].(map[string]any)["id"] != mine {
		t.Fatalf("what is left: %v", list)
	}
}
