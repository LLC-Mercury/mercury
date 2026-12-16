package identity

import (
	"context"
	"errors"
	"testing"
)

const issuer = "https://idp.example"

func profile(email, sub string) SSOProfile {
	return SSOProfile{Issuer: issuer, Subject: sub, Email: email, Name: "Zed", Locale: "en-GB"}
}

func TestSSOCreatesAccountWhenSignupOpen(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	sess, err := s.LoginSSO(ctx, profile("Zed@Corp.com", "s1"), SSOPolicy{AllowSignup: true}, ClientMeta{})
	if err != nil {
		t.Fatal(err)
	}
	if sess.Account.Email != "zed@corp.com" || sess.Account.Locale != "en" || sess.AccessToken == "" || sess.RefreshToken == "" {
		t.Fatalf("%+v", sess.Account)
	}
	if o, _ := s.ListOrbits(ctx, sess.Account.ID); len(o) != 1 || o[0].Role != RoleOwner {
		t.Fatalf("orbits %+v", o)
	}
	// Second login: same account, session works with refresh.
	again, err := s.LoginSSO(ctx, profile("zed@corp.com", "s1"), SSOPolicy{}, ClientMeta{})
	if err != nil || again.Account.ID != sess.Account.ID {
		t.Fatalf("again: %v", err)
	}
	if _, err := s.Refresh(ctx, again.RefreshToken, ClientMeta{}); err != nil {
		t.Fatal(err)
	}
	// The generated password is unusable.
	if _, err := s.Login(ctx, "zed@corp.com", "", ClientMeta{}); err == nil {
		t.Fatal("password login must not work for an SSO-only account")
	}
}

func TestSSOLinksExistingAccountByEmail(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	ann := register(t, s, "ann@corp.com")
	sess, err := s.LoginSSO(ctx, profile("ann@corp.com", "a1"), SSOPolicy{AllowSignup: false}, ClientMeta{})
	if err != nil || sess.Account.ID != ann.Account.ID {
		t.Fatalf("link: %v", err)
	}
	if n, _ := s.SSOIdentityCount(ctx, ann.Account.ID); n != 1 {
		t.Fatalf("identities %d", n)
	}
	// Later the IdP changes the email: the identity still maps to the same account.
	sess, err = s.LoginSSO(ctx, profile("ann.new@corp.com", "a1"), SSOPolicy{}, ClientMeta{})
	if err != nil || sess.Account.ID != ann.Account.ID {
		t.Fatalf("by subject: %v", err)
	}
	// Linking turns the old password off.
	if _, err := s.Login(ctx, "ann@corp.com", "correct horse", ClientMeta{}); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("password must be off after linking, got %v", err)
	}
}

func TestSSOLinkKillsPreHijackedPasswordAndSessions(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	attacker := register(t, s, "victim@corp.test") // registers the victim's address first
	if _, err := s.LoginSSO(ctx, profile("victim@corp.test", "v1"), SSOPolicy{}, ClientMeta{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Login(ctx, "victim@corp.test", "correct horse", ClientMeta{}); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("attacker password must fail, got %v", err)
	}
	if _, err := s.Refresh(ctx, attacker.RefreshToken, ClientMeta{}); !errors.Is(err, ErrRefreshInvalid) {
		t.Fatalf("attacker refresh token must fail, got %v", err)
	}
	if _, _, err := s.CheckAccess(ctx, attacker.AccessToken); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("attacker access token must die at once, got %v", err)
	}
	var n int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = 'account.password.disabled' AND actor_id = ?`, attacker.Account.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("audit entry: %d %v", n, err)
	}
	// SSO keeps working.
	if _, err := s.LoginSSO(ctx, profile("victim@corp.test", "v1"), SSOPolicy{}, ClientMeta{}); err != nil {
		t.Fatal(err)
	}
}

func TestSSOSignupClosedNeedsInvite(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	if _, err := s.LoginSSO(ctx, profile("new@corp.com", "n1"), SSOPolicy{}, ClientMeta{}); !errors.Is(err, ErrSSOSignupClosed) {
		t.Fatalf("want closed, got %v", err)
	}
	ann := register(t, s, "ann@corp.com")
	if _, _, err := s.CreateInvite(ctx, firstOrbit(t, s, ann.Account.ID), ann.Account.ID, "new@corp.com", RoleEditor); err != nil {
		t.Fatal(err)
	}
	sess, err := s.LoginSSO(ctx, profile("new@corp.com", "n1"), SSOPolicy{}, ClientMeta{})
	if err != nil || sess.Account.Email != "new@corp.com" {
		t.Fatalf("invited signup: %v", err)
	}
}

func TestSSODomainsAndDisabledAccount(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	pol := SSOPolicy{AllowSignup: true, AllowedDomains: []string{"corp.com"}}
	if _, err := s.LoginSSO(ctx, profile("x@other.org", "o1"), pol, ClientMeta{}); !errors.Is(err, ErrSSODomain) {
		t.Fatalf("want domain error, got %v", err)
	}
	if _, err := s.LoginSSO(ctx, profile("x@evilcorp.com", "o2"), pol, ClientMeta{}); !errors.Is(err, ErrSSODomain) {
		t.Fatalf("suffix must not match: %v", err)
	}
	sess, err := s.LoginSSO(ctx, profile("x@corp.com", "o3"), pol, ClientMeta{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.W.ExecContext(ctx, `UPDATE accounts SET status = 'disabled' WHERE id = ?`, sess.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoginSSO(ctx, profile("x@corp.com", "o3"), pol, ClientMeta{}); !errors.Is(err, ErrAccountDisabled) {
		t.Fatalf("disabled: %v", err)
	}
}
