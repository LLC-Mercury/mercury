package identity

import (
	"context"
	"errors"
	"testing"
	"time"
)

func firstOrbit(t *testing.T, s *Service, accountID string) string {
	t.Helper()
	orbits, err := s.ListOrbits(context.Background(), accountID)
	if err != nil || len(orbits) == 0 {
		t.Fatalf("orbits: %v", err)
	}
	return orbits[0].ID
}

func TestInviteAcceptFlow(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	ann := register(t, s, "ann@b.co")
	bob := register(t, s, "bob@b.co")
	orbit := firstOrbit(t, s, ann.Account.ID)

	inv, token, err := s.CreateInvite(ctx, orbit, ann.Account.ID, "Bob@B.co", RoleEditor)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Email != "bob@b.co" {
		t.Fatalf("email not normalized: %s", inv.Email)
	}
	p, err := s.PreviewInvite(ctx, token)
	if err != nil || p.InviterName != "Ann" || p.Role != RoleEditor {
		t.Fatalf("preview %+v %v", p, err)
	}

	o, m, err := s.AcceptInvite(ctx, token, bob.Account.ID)
	if err != nil || o.ID != orbit || o.Role != RoleEditor || m == nil {
		t.Fatalf("accept: %+v %+v %v", o, m, err)
	}
	if _, _, err := s.AcceptInvite(ctx, token, bob.Account.ID); !errors.Is(err, ErrInviteInvalid) {
		t.Fatalf("second accept must fail: %v", err)
	}
	if _, _, err := s.CreateInvite(ctx, orbit, ann.Account.ID, "bob@b.co", RoleViewer); !errors.Is(err, ErrAlreadyMember) {
		t.Fatalf("invite existing member: %v", err)
	}
}

func TestInviteEmailMustMatch(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	ann := register(t, s, "ann@b.co")
	eve := register(t, s, "eve@b.co")
	orbit := firstOrbit(t, s, ann.Account.ID)
	_, token, _ := s.CreateInvite(ctx, orbit, ann.Account.ID, "bob@b.co", RoleViewer)
	if _, _, err := s.AcceptInvite(ctx, token, eve.Account.ID); !errors.Is(err, ErrInviteEmailMismatch) {
		t.Fatalf("eve must not use bob's invite: %v", err)
	}
	if _, err := s.Role(ctx, orbit, eve.Account.ID); !errors.Is(err, ErrForbidden) {
		t.Fatal("eve must not have joined")
	}
}

func TestInviteExpiryRevokeAndReplace(t *testing.T) {
	s, c := newTestService(t)
	ctx := context.Background()
	ann := register(t, s, "ann@b.co")
	orbit := firstOrbit(t, s, ann.Account.ID)

	_, old, _ := s.CreateInvite(ctx, orbit, ann.Account.ID, "bob@b.co", RoleViewer)
	inv, fresh, _ := s.CreateInvite(ctx, orbit, ann.Account.ID, "bob@b.co", RoleEditor)
	if _, err := s.PreviewInvite(ctx, old); !errors.Is(err, ErrInviteInvalid) {
		t.Fatalf("older invite must be replaced: %v", err)
	}
	list, _ := s.ListInvites(ctx, orbit, ann.Account.ID)
	if len(list) != 1 || list[0].ID != inv.ID {
		t.Fatalf("pending invites %+v", list)
	}
	if err := s.RevokeInvite(ctx, orbit, ann.Account.ID, inv.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PreviewInvite(ctx, fresh); !errors.Is(err, ErrInviteInvalid) {
		t.Fatalf("revoked: %v", err)
	}

	_, tok, _ := s.CreateInvite(ctx, orbit, ann.Account.ID, "carl@b.co", RoleViewer)
	c.t = c.t.Add(InviteTTL + time.Minute)
	if _, err := s.PreviewInvite(ctx, tok); !errors.Is(err, ErrInviteInvalid) {
		t.Fatalf("expired: %v", err)
	}
}

// join adds email's account to the orbit with role via an invite from inviter.
func join(t *testing.T, s *Service, orbit, inviterID string, who *Session, role string) {
	t.Helper()
	ctx := context.Background()
	_, tok, err := s.CreateInvite(ctx, orbit, inviterID, who.Account.Email, role)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AcceptInvite(ctx, tok, who.Account.ID); err != nil {
		t.Fatal(err)
	}
}

func TestRolePermissions(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	owner := register(t, s, "owner@b.co")
	admin := register(t, s, "admin@b.co")
	editor := register(t, s, "editor@b.co")
	orbit := firstOrbit(t, s, owner.Account.ID)
	join(t, s, orbit, owner.Account.ID, admin, RoleAdmin)
	join(t, s, orbit, admin.Account.ID, editor, RoleEditor)

	// Admins cannot create other admins; editors cannot invite at all.
	if _, _, err := s.CreateInvite(ctx, orbit, admin.Account.ID, "x@b.co", RoleAdmin); !errors.Is(err, ErrForbidden) {
		t.Fatalf("admin inviting admin: %v", err)
	}
	if _, _, err := s.CreateInvite(ctx, orbit, editor.Account.ID, "x@b.co", RoleViewer); !errors.Is(err, ErrForbidden) {
		t.Fatalf("editor inviting: %v", err)
	}
	// Nobody touches a peer or a superior; owner manages everyone below.
	if err := s.ChangeRole(ctx, orbit, admin.Account.ID, owner.Account.ID, RoleViewer); !errors.Is(err, ErrForbidden) {
		t.Fatalf("admin demoting owner: %v", err)
	}
	if err := s.ChangeRole(ctx, orbit, admin.Account.ID, editor.Account.ID, RoleViewer); err != nil {
		t.Fatalf("admin demoting editor: %v", err)
	}
	if err := s.ChangeRole(ctx, orbit, owner.Account.ID, admin.Account.ID, RoleEditor); err != nil {
		t.Fatalf("owner demoting admin: %v", err)
	}
	if err := s.RemoveMember(ctx, orbit, editor.Account.ID, admin.Account.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer removing editor: %v", err)
	}
	// Anyone can leave; the last owner cannot.
	if err := s.RemoveMember(ctx, orbit, editor.Account.ID, editor.Account.ID); err != nil {
		t.Fatalf("leave: %v", err)
	}
	if err := s.RemoveMember(ctx, orbit, owner.Account.ID, owner.Account.ID); !errors.Is(err, ErrLastOwner) {
		t.Fatalf("last owner leaving: %v", err)
	}
}

func TestInviteDiesWithTheInvitersPower(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) (*Service, string, *Session, string) {
		s, _ := newTestService(t)
		owner := register(t, s, "owner@b.co")
		admin := register(t, s, "admin@b.co")
		orbit := firstOrbit(t, s, owner.Account.ID)
		join(t, s, orbit, owner.Account.ID, admin, RoleAdmin)
		_ = admin
		return s, orbit, admin, owner.Account.ID
	}
	invite := func(t *testing.T, s *Service, orbit string, admin *Session) (string, *Session) {
		bob := register(t, s, "bob"+t.Name()[len(t.Name())-1:]+"@b.co")
		_, token, err := s.CreateInvite(ctx, orbit, admin.Account.ID, bob.Account.Email, RoleEditor)
		if err != nil {
			t.Fatal(err)
		}
		return token, bob
	}

	t.Run("removed", func(t *testing.T) {
		s, orbit, admin, owner := setup(t)
		token, bob := invite(t, s, orbit, admin)
		if err := s.RemoveMember(ctx, orbit, owner, admin.Account.ID); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.AcceptInvite(ctx, token, bob.Account.ID); !errors.Is(err, ErrInviteInvalid) {
			t.Fatalf("accepted an invite from a removed admin: %v", err)
		}
	})
	t.Run("demoted", func(t *testing.T) {
		s, orbit, admin, owner := setup(t)
		token, bob := invite(t, s, orbit, admin)
		if err := s.ChangeRole(ctx, orbit, owner, admin.Account.ID, RoleEditor); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.AcceptInvite(ctx, token, bob.Account.ID); !errors.Is(err, ErrInviteInvalid) {
			t.Fatalf("accepted an invite from a demoted admin: %v", err)
		}
		invs, _ := s.ListInvites(ctx, orbit, owner)
		if len(invs) != 0 {
			t.Fatalf("invites still pending: %d", len(invs))
		}
	})
	t.Run("inviter's role dropped behind the service's back", func(t *testing.T) {
		s, orbit, admin, _ := setup(t)
		token, bob := invite(t, s, orbit, admin)
		if _, err := s.db.W.Exec(`UPDATE orbit_members SET role = 'viewer' WHERE orbit_id = ? AND account_id = ?`, orbit, admin.Account.ID); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.AcceptInvite(ctx, token, bob.Account.ID); !errors.Is(err, ErrInviteInvalid) {
			t.Fatalf("accept: %v", err)
		}
	})
	t.Run("still fine", func(t *testing.T) {
		s, orbit, admin, _ := setup(t)
		token, bob := invite(t, s, orbit, admin)
		if _, _, err := s.AcceptInvite(ctx, token, bob.Account.ID); err != nil {
			t.Fatal(err)
		}
	})
}

func TestResendInviteReplacesThePendingOne(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestService(t)
	ann := register(t, s, "ann@example.com")
	orbit := firstOrbit(t, s, ann.Account.ID)
	inv, oldTok, err := s.CreateInvite(ctx, orbit, ann.Account.ID, "bob@example.com", RoleEditor)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.PendingInvite(ctx, orbit, ann.Account.ID, inv.ID)
	if err != nil || got.Email != "bob@example.com" || got.Role != RoleEditor {
		t.Fatalf("pending: %+v %v", got, err)
	}
	next, newTok, err := s.ResendInvite(ctx, orbit, ann.Account.ID, inv.ID)
	if err != nil || next.ID == inv.ID || newTok == oldTok || next.Role != RoleEditor {
		t.Fatalf("resend: %+v %v", next, err)
	}
	if _, err := s.PreviewInvite(ctx, oldTok); err == nil {
		t.Fatal("the old link still works")
	}
	if _, err := s.PreviewInvite(ctx, newTok); err != nil {
		t.Fatalf("new link: %v", err)
	}
	if _, _, err := s.ResendInvite(ctx, orbit, ann.Account.ID, inv.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("resending the replaced invite: %v", err)
	}
}
