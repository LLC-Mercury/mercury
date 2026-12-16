package identity

import (
	"context"
	"errors"
	"testing"
)

func TestListAuditPagingFilterAndAccess(t *testing.T) {
	s, clk := newTestService(t)
	ctx := context.Background()
	ann := register(t, s, "ann@b.co")
	bob := register(t, s, "bob@b.co")
	orbit := firstOrbit(t, s, ann.Account.ID)
	if _, token, err := s.CreateInvite(ctx, orbit, ann.Account.ID, "bob@b.co", RoleViewer); err != nil {
		t.Fatal(err)
	} else if _, _, err := s.AcceptInvite(ctx, token, bob.Account.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		clk.t = clk.t.Add(1e9)
		if err := s.Audit(ctx, orbit, ann.Account.ID, "provider.add", "p", map[string]any{"n": i}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ChangeRole(ctx, orbit, ann.Account.ID, bob.Account.ID, RoleEditor); err != nil {
		t.Fatal(err)
	}

	var all []AuditEntry
	cursor := ""
	pages := 0
	for {
		page, next, err := s.ListAudit(ctx, orbit, ann.Account.ID, AuditQuery{Limit: 3, Before: cursor})
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, page...)
		pages++
		if next == "" {
			break
		}
		cursor = next
	}
	if len(all) < 8 || pages < 3 {
		t.Fatalf("entries %d pages %d", len(all), pages)
	}
	seen := map[string]bool{}
	for i, e := range all {
		if seen[e.ID] {
			t.Fatal("duplicate across pages")
		}
		seen[e.ID] = true
		if i > 0 && e.CreatedAt.After(all[i-1].CreatedAt) {
			t.Fatal("not newest first")
		}
	}
	if all[0].Action != "member.role" || all[0].ActorEmail != "ann@b.co" || all[0].TargetLabel != "bob@b.co → editor" {
		t.Fatalf("first entry %+v", all[0])
	}

	inv, _, err := s.ListAudit(ctx, orbit, ann.Account.ID, AuditQuery{Action: "invite.*"})
	if err != nil || len(inv) != 2 {
		t.Fatalf("invite group: %d %v", len(inv), err)
	}
	one, _, _ := s.ListAudit(ctx, orbit, ann.Account.ID, AuditQuery{Action: "provider.add"})
	if len(one) != 4 || string(one[0].Meta) != `{"n":3}` {
		t.Fatalf("exact filter: %+v", one)
	}
	if none, _, _ := s.ListAudit(ctx, orbit, ann.Account.ID, AuditQuery{Action: "%.*"}); len(none) != 0 {
		t.Fatal("LIKE wildcards must be escaped")
	}

	// Editors cannot read the log; strangers get forbidden.
	if _, _, err := s.ListAudit(ctx, orbit, bob.Account.ID, AuditQuery{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("editor: %v", err)
	}
	carl := register(t, s, "carl@b.co")
	if _, _, err := s.ListAudit(ctx, orbit, carl.Account.ID, AuditQuery{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("stranger: %v", err)
	}
	if _, _, err := s.ListAudit(ctx, orbit, ann.Account.ID, AuditQuery{Before: "junk"}); err == nil {
		t.Fatal("bad cursor must fail")
	}
}
