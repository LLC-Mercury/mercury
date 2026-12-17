package identity

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestResetRequestForUnknownAndDisabledAccounts(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestService(t)
	sess := register(t, s, "ann@example.com")
	for _, email := range []string{"nobody@example.com", "", "not an address"} {
		if r, err := s.RequestPasswordReset(ctx, email); r != nil || err != nil {
			t.Fatalf("%q: %v %v", email, r, err)
		}
	}
	if _, err := s.db.W.Exec(`UPDATE accounts SET status = 'disabled' WHERE id = ?`, sess.Account.ID); err != nil {
		t.Fatal(err)
	}
	if r, err := s.RequestPasswordReset(ctx, "ann@example.com"); r != nil || err != nil {
		t.Fatalf("disabled: %v %v", r, err)
	}
	var n int
	s.db.R.QueryRow(`SELECT COUNT(*) FROM password_resets`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d tokens made for accounts that cannot reset", n)
	}
}

func TestResetTokenLifetimeUsesTheClock(t *testing.T) {
	ctx := context.Background()
	s, clk := newTestService(t)
	register(t, s, "ann@example.com")
	req, err := s.RequestPasswordReset(ctx, "Ann@Example.com")
	if err != nil || req == nil {
		t.Fatalf("request: %v %v", req, err)
	}
	if len(req.Token) < 43 || !req.HasPassword || req.Email != "ann@example.com" {
		t.Fatalf("request %+v", req)
	}
	clk.t = clk.t.Add(ResetTTL - time.Minute)
	if err := s.CheckPasswordReset(ctx, req.Token); err != nil {
		t.Fatalf("29 minutes in: %v", err)
	}
	clk.t = clk.t.Add(2 * time.Minute)
	if err := s.CheckPasswordReset(ctx, req.Token); !errors.Is(err, ErrResetInvalid) {
		t.Fatalf("31 minutes in: %v", err)
	}
	if err := s.ResetPassword(ctx, req.Token, "brand new horse"); !errors.Is(err, ErrResetInvalid) {
		t.Fatalf("reset after expiry: %v", err)
	}
	// The password did not change.
	if _, err := s.Login(ctx, "ann@example.com", "correct horse", ClientMeta{}); err != nil {
		t.Fatalf("old password after a failed reset: %v", err)
	}
}

func TestResetIsAtomicAndSingleUse(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestService(t)
	sess := register(t, s, "ann@example.com")
	req, _ := s.RequestPasswordReset(ctx, "ann@example.com")

	var ve *ValidationError
	if err := s.ResetPassword(ctx, req.Token, "short"); !errors.As(err, &ve) || ve.Field != "new_password" || ve.Reason != "too_short" {
		t.Fatalf("short password: %v", err)
	}
	if err := s.CheckPasswordReset(ctx, req.Token); err != nil {
		t.Fatalf("a refused password must not spend the link: %v", err)
	}
	if err := s.ResetPassword(ctx, req.Token, "brand new horse"); err != nil {
		t.Fatal(err)
	}
	// Refresh token and access token of the old session are dead.
	if _, err := s.Refresh(ctx, sess.RefreshToken, ClientMeta{}); !errors.Is(err, ErrRefreshInvalid) {
		t.Fatalf("refresh after reset: %v", err)
	}
	s.SetSessionCacheTTL(0)
	if _, _, err := s.CheckAccess(ctx, sess.AccessToken); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("access token after reset: %v", err)
	}
	if err := s.ResetPassword(ctx, req.Token, "yet another horse"); !errors.Is(err, ErrResetInvalid) {
		t.Fatalf("second use: %v", err)
	}
	if _, err := s.Login(ctx, "ann@example.com", "brand new horse", ClientMeta{}); err != nil {
		t.Fatalf("new password: %v", err)
	}
}

func TestResetRacingRequestsSpendTheLinkOnce(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestService(t)
	register(t, s, "ann@example.com")
	req, _ := s.RequestPasswordReset(ctx, "ann@example.com")
	const n = 6
	results := make(chan error, n)
	for i := 0; i < n; i++ {
		go func() { results <- s.ResetPassword(ctx, req.Token, "brand new horse") }()
	}
	ok := 0
	for i := 0; i < n; i++ {
		err := <-results
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrResetInvalid), errors.Is(err, ErrBusy):
		default:
			t.Fatalf("unexpected: %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d requests won, want 1", ok)
	}
}

func TestResetCancelsOtherLinksAndDisabledAccountsCannotReset(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestService(t)
	sess := register(t, s, "ann@example.com")
	a, _ := s.RequestPasswordReset(ctx, "ann@example.com")
	b, _ := s.RequestPasswordReset(ctx, "ann@example.com")
	if err := s.CheckPasswordReset(ctx, a.Token); !errors.Is(err, ErrResetInvalid) {
		t.Fatalf("older link after a newer request: %v", err)
	}
	if _, err := s.db.W.Exec(`UPDATE accounts SET status = 'disabled' WHERE id = ?`, sess.Account.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ResetPassword(ctx, b.Token, "brand new horse"); !errors.Is(err, ErrAccountDisabled) {
		t.Fatalf("disabled account: %v", err)
	}
}

func TestResetGivesAnSSOAccountItsFirstPassword(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestService(t)
	sess := register(t, s, "ann@example.com")
	if _, err := s.db.W.Exec(`UPDATE accounts SET password_hash = '' WHERE id = ?`, sess.Account.ID); err != nil {
		t.Fatal(err)
	}
	req, _ := s.RequestPasswordReset(ctx, "ann@example.com")
	if req.HasPassword {
		t.Fatal("HasPassword for an account without one")
	}
	if err := s.ResetPassword(ctx, req.Token, "first password ever"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.HasPassword(ctx, sess.Account.ID); !ok {
		t.Fatal("no password after reset")
	}
}

func TestCleanupDropsOldResetLinks(t *testing.T) {
	ctx := context.Background()
	s, clk := newTestService(t)
	register(t, s, "ann@example.com")
	s.RequestPasswordReset(ctx, "ann@example.com")
	clk.t = clk.t.Add(25 * time.Hour)
	if _, err := s.CleanupExpiredSessions(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	s.db.R.QueryRow(`SELECT COUNT(*) FROM password_resets`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d links left", n)
	}
}
