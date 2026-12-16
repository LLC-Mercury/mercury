package identity

import (
	"context"
	"crypto/rand"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"mercury/internal/secrets"
	"mercury/internal/store"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newTestService(t *testing.T) (*Service, *clock) {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "id.db"))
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
	c := &clock{t: time.Now()}
	svc, err := NewService(db, kr, NewPasswordHasher(2), c.now)
	if err != nil {
		t.Fatal(err)
	}
	return svc, c
}

func register(t *testing.T, s *Service, email string) *Session {
	t.Helper()
	sess, err := s.Register(context.Background(), RegisterInput{Email: email, Password: "correct horse", Name: "Ann"}, ClientMeta{})
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

func TestRegisterCreatesOwnedOrbit(t *testing.T) {
	s, _ := newTestService(t)
	sess := register(t, s, "Ann@Example.com")
	if sess.Account.Email != "ann@example.com" {
		t.Fatalf("email not normalized: %s", sess.Account.Email)
	}
	orbits, err := s.ListOrbits(context.Background(), sess.Account.ID)
	if err != nil || len(orbits) != 1 || orbits[0].Role != RoleOwner {
		t.Fatalf("orbits %+v err %v", orbits, err)
	}
	if id, err := s.VerifyAccess(sess.AccessToken); err != nil || id != sess.Account.ID {
		t.Fatalf("access token: %v", err)
	}
}

func TestRegisterValidationAndDuplicates(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	var ve *ValidationError
	if _, err := s.Register(ctx, RegisterInput{Email: "bad", Password: "correct horse", Name: "A"}, ClientMeta{}); !errors.As(err, &ve) {
		t.Fatalf("bad email: %v", err)
	}
	if _, err := s.Register(ctx, RegisterInput{Email: "a@b.co", Password: "short", Name: "A"}, ClientMeta{}); !errors.As(err, &ve) {
		t.Fatalf("short password: %v", err)
	}
	register(t, s, "a@b.co")
	if _, err := s.Register(ctx, RegisterInput{Email: "A@B.CO", Password: "correct horse", Name: "A"}, ClientMeta{}); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("duplicate: %v", err)
	}
}

func TestLogin(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	register(t, s, "a@b.co")
	if _, err := s.Login(ctx, "a@b.co", "wrong password", ClientMeta{}); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	if _, err := s.Login(ctx, "nobody@b.co", "correct horse", ClientMeta{}); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("unknown email: %v", err)
	}
	if _, err := s.Login(ctx, " A@B.co ", "correct horse", ClientMeta{}); err != nil {
		t.Fatalf("login: %v", err)
	}
}

func TestRefreshRotationAndReuseDetection(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	first := register(t, s, "a@b.co")

	second, err := s.Refresh(ctx, first.RefreshToken, ClientMeta{})
	if err != nil {
		t.Fatal(err)
	}
	if second.RefreshToken == first.RefreshToken {
		t.Fatal("refresh token must rotate")
	}
	// Replaying the spent token revokes the family, including the fresh token.
	if _, err := s.Refresh(ctx, first.RefreshToken, ClientMeta{}); !errors.Is(err, ErrRefreshReused) {
		t.Fatalf("reuse: %v", err)
	}
	if _, err := s.Refresh(ctx, second.RefreshToken, ClientMeta{}); !errors.Is(err, ErrRefreshInvalid) {
		t.Fatalf("family must be revoked: %v", err)
	}
}

func TestRefreshExpiryAndLogout(t *testing.T) {
	s, c := newTestService(t)
	ctx := context.Background()
	sess := register(t, s, "a@b.co")
	if err := s.Logout(ctx, sess.RefreshToken); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Refresh(ctx, sess.RefreshToken, ClientMeta{}); !errors.Is(err, ErrRefreshInvalid) {
		t.Fatalf("after logout: %v", err)
	}

	sess2, _ := s.Login(ctx, "a@b.co", "correct horse", ClientMeta{})
	c.t = c.t.Add(RefreshTTL + time.Minute)
	if _, err := s.Refresh(ctx, sess2.RefreshToken, ClientMeta{}); !errors.Is(err, ErrRefreshInvalid) {
		t.Fatalf("expired: %v", err)
	}
	if _, err := s.VerifyAccess(sess2.AccessToken); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("access token must expire: %v", err)
	}
}

func TestOrbitIsolation(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	ann := register(t, s, "ann@b.co")
	bob := register(t, s, "bob@b.co")
	o, err := s.CreateOrbit(ctx, ann.Account.ID, "Team")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetOrbit(ctx, o.ID, bob.Account.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("bob must not see ann's orbit: %v", err)
	}
	if _, err := s.ListMembers(ctx, o.ID, bob.Account.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("bob must not list members: %v", err)
	}
	members, err := s.ListMembers(ctx, o.ID, ann.Account.ID)
	if err != nil || len(members) != 1 || members[0].Role != RoleOwner {
		t.Fatalf("members %+v err %v", members, err)
	}
}

func TestPasswordHashFormat(t *testing.T) {
	h := NewPasswordHasher(1)
	ctx := context.Background()
	enc, err := h.Hash(ctx, "secret-pass")
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := h.Verify(ctx, "secret-pass", enc); !ok {
		t.Fatal("must verify")
	}
	if ok, _ := h.Verify(ctx, "secret-Pass", enc); ok {
		t.Fatal("must not verify a different password")
	}
}

func TestCheckAccessFollowsSessionAndAccountState(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestService(t)
	s.SetSessionCacheTTL(0)
	sess := register(t, s, "ann@example.com")
	if _, _, err := s.CheckAccess(ctx, sess.AccessToken); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CheckAccess(ctx, "garbage"); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("garbage: %v", err)
	}
	if err := s.Logout(ctx, sess.RefreshToken); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CheckAccess(ctx, sess.AccessToken); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("after logout: %v", err)
	}
	// A revocation made by "another process" (straight in the database) is
	// found by the lookup.
	s2 := register(t, s, "bob@example.com")
	if _, err := s.db.W.Exec(`UPDATE refresh_tokens SET revoked_at = 1 WHERE account_id = ?`, s2.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CheckAccess(ctx, s2.AccessToken); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("db-side revoke: %v", err)
	}
	// Refresh-token reuse revokes the family and its access token.
	s3 := register(t, s, "cy@example.com")
	next, err := s.Refresh(ctx, s3.RefreshToken, ClientMeta{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CheckAccess(ctx, next.AccessToken); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Refresh(ctx, s3.RefreshToken, ClientMeta{}); !errors.Is(err, ErrRefreshReused) {
		t.Fatalf("reuse: %v", err)
	}
	if _, _, err := s.CheckAccess(ctx, next.AccessToken); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("after reuse: %v", err)
	}
	// A disabled account, and a token without a session.
	s4 := register(t, s, "di@example.com")
	legacy, _, _ := s.tokens.Issue(s4.Account.ID, "")
	if _, _, err := s.CheckAccess(ctx, legacy); err != nil {
		t.Fatalf("legacy token: %v", err)
	}
	if _, err := s.db.W.Exec(`UPDATE accounts SET status = 'disabled' WHERE id = ?`, s4.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CheckAccess(ctx, s4.AccessToken); !errors.Is(err, ErrAccountDisabled) {
		t.Fatalf("disabled: %v", err)
	}
	if _, _, err := s.CheckAccess(ctx, legacy); !errors.Is(err, ErrAccountDisabled) {
		t.Fatalf("disabled legacy: %v", err)
	}
}
