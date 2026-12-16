package identity

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func login(t *testing.T, s *Service, email, ua string) *Session {
	t.Helper()
	sess, err := s.Login(context.Background(), email, "correct horse", ClientMeta{UserAgent: ua, IP: "10.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

func sessionOf(t *testing.T, s *Service, sess *Session) string {
	t.Helper()
	_, sid, err := s.VerifyAccessSession(sess.AccessToken)
	if err != nil || sid == "" {
		t.Fatalf("session claim: %q %v", sid, err)
	}
	return sid
}

func TestSessionsListAndRevoke(t *testing.T) {
	s, clk := newTestService(t)
	ctx := context.Background()
	first := register(t, s, "ann@example.com")
	clk.t = clk.t.Add(time.Minute)
	long := strings.Repeat("ю", 500)
	second := login(t, s, "ann@example.com", long)
	cur := sessionOf(t, s, first)
	other := sessionOf(t, s, second)

	// A refresh keeps the session and moves its last-used time.
	clk.t = clk.t.Add(time.Hour)
	rot, err := s.Refresh(ctx, first.RefreshToken, ClientMeta{UserAgent: "Console/1", IP: "10.0.0.2"})
	if err != nil {
		t.Fatal(err)
	}
	if sessionOf(t, s, rot) != cur {
		t.Fatal("a refresh must stay in the same session")
	}
	list, err := s.Sessions(ctx, first.Account.ID, cur)
	if err != nil || len(list) != 2 {
		t.Fatalf("sessions: %+v %v", list, err)
	}
	if list[0].ID != cur || !list[0].Current || list[1].Current {
		t.Fatalf("order or current flag: %+v", list)
	}
	if list[0].UserAgent != "Console/1" || list[0].IP != "10.0.0.2" || !list[0].LastUsedAt.After(list[0].CreatedAt) {
		t.Fatalf("details: %+v", list[0])
	}
	if n := len([]rune(list[1].UserAgent)); n != 200 {
		t.Fatalf("user agent not capped: %d", n)
	}

	// Another account cannot touch it; the owner can.
	stranger := register(t, s, "x@example.com")
	if err := s.RevokeSession(ctx, stranger.Account.ID, other); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign revoke: %v", err)
	}
	if err := s.RevokeSession(ctx, first.Account.ID, other); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Refresh(ctx, second.RefreshToken, ClientMeta{}); !errors.Is(err, ErrRefreshInvalid) {
		t.Fatalf("revoked session refreshed: %v", err)
	}
	if err := s.RevokeSession(ctx, first.Account.ID, other); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoking twice: %v", err)
	}

	// Everything but the current one.
	login(t, s, "ann@example.com", "a")
	login(t, s, "ann@example.com", "b")
	n, err := s.RevokeOtherSessions(ctx, first.Account.ID, cur)
	if err != nil || n != 2 {
		t.Fatalf("revoke others: %d %v", n, err)
	}
	list, _ = s.Sessions(ctx, first.Account.ID, cur)
	if len(list) != 1 || !list[0].Current {
		t.Fatalf("after revoke others: %+v", list)
	}
	if _, err := s.Refresh(ctx, rot.RefreshToken, ClientMeta{}); err != nil {
		t.Fatalf("the current session must survive: %v", err)
	}
	if !contains(auditActions(t, s, ""), "session.revoke") {
		// account-level entries have no orbit; look them up by actor
		var c int
		s.db.R.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE actor_id = ? AND action LIKE 'session.revoke%'`, first.Account.ID).Scan(&c)
		if c != 2 {
			t.Fatalf("audit entries: %d", c)
		}
	}
}

func TestChangePassword(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	first := register(t, s, "ann@example.com")
	second := login(t, s, "ann@example.com", "other")
	keep := sessionOf(t, s, first)
	id := first.Account.ID
	var ve *ValidationError

	if err := s.ChangePassword(ctx, id, keep, "", "new password 1", true); !errors.As(err, &ve) || ve.Field != "current_password" {
		t.Fatalf("missing current: %v", err)
	}
	if err := s.ChangePassword(ctx, id, keep, "not it", "new password 1", true); !errors.As(err, &ve) || ve.Reason != "wrong" {
		t.Fatalf("wrong current: %v", err)
	}
	if err := s.ChangePassword(ctx, id, keep, "correct horse", "short", true); !errors.As(err, &ve) || ve.Field != "new_password" || ve.Reason != "too_short" {
		t.Fatalf("weak new: %v", err)
	}
	if err := s.ChangePassword(ctx, id, keep, "correct horse", "new password 1", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Login(ctx, "ann@example.com", "correct horse", ClientMeta{}); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("old password still works: %v", err)
	}
	if _, err := s.Login(ctx, "ann@example.com", "new password 1", ClientMeta{}); err != nil {
		t.Fatalf("new password: %v", err)
	}
	if _, err := s.Refresh(ctx, second.RefreshToken, ClientMeta{}); !errors.Is(err, ErrRefreshInvalid) {
		t.Fatalf("other session survived: %v", err)
	}
	if _, err := s.Refresh(ctx, first.RefreshToken, ClientMeta{}); err != nil {
		t.Fatalf("current session must survive: %v", err)
	}
}

func TestSSOAccountSetsFirstPassword(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	sess := register(t, s, "sso@example.com")
	id := sess.Account.ID
	// What single sign-on leaves behind: an unusable hash and no password date.
	if _, err := s.db.W.Exec(`UPDATE accounts SET password_set_at = NULL WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if has, _ := s.HasPassword(ctx, id); has {
		t.Fatal("must report no password")
	}
	if err := s.ChangePassword(ctx, id, "", "", "first password", false); !errors.Is(err, ErrPasswordLoginOff) {
		t.Fatalf("password sign-in off: %v", err)
	}
	if err := s.ChangePassword(ctx, id, "", "", "first password", true); err != nil {
		t.Fatal(err)
	}
	if has, _ := s.HasPassword(ctx, id); !has {
		t.Fatal("password not recorded")
	}
	if _, err := s.Login(ctx, "sso@example.com", "first password", ClientMeta{}); err != nil {
		t.Fatalf("login with the first password: %v", err)
	}
	// From now on the current password is required.
	if err := s.ChangePassword(ctx, id, "", "", "another one 1", true); err == nil {
		t.Fatal("current password must be required once set")
	}
}
