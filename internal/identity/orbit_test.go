package identity

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func auditActions(t *testing.T, s *Service, orbitID string) []string {
	t.Helper()
	rows, err := s.db.R.Query(`SELECT action FROM audit_log WHERE orbit_id = ? ORDER BY created_at, rowid`, orbitID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		rows.Scan(&a)
		out = append(out, a)
	}
	return out
}

func orbitOf(t *testing.T, s *Service, acc string) string {
	t.Helper()
	o, err := s.ListOrbits(context.Background(), acc)
	if err != nil || len(o) == 0 {
		t.Fatalf("orbits %v %v", o, err)
	}
	return o[0].ID
}

// joinAs makes email a member of orbitID with role, through an invite.
func joinAs(t *testing.T, s *Service, orbitID, ownerID, email, role string) *Session {
	t.Helper()
	ctx := context.Background()
	_, tok, err := s.CreateInvite(ctx, orbitID, ownerID, email, role)
	if err != nil {
		t.Fatal(err)
	}
	sess := register(t, s, email)
	if _, _, err := s.AcceptInvite(ctx, tok, sess.Account.ID); err != nil {
		t.Fatal(err)
	}
	return sess
}

func TestRenameOrbit(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	ann := register(t, s, "ann@example.com")
	orbit := orbitOf(t, s, ann.Account.ID)
	ed := joinAs(t, s, orbit, ann.Account.ID, "ed@example.com", "editor")
	ad := joinAs(t, s, orbit, ann.Account.ID, "ad@example.com", "editor")
	if err := s.ChangeRole(ctx, orbit, ann.Account.ID, ad.Account.ID, RoleAdmin); err != nil {
		t.Fatal(err)
	}

	o, err := s.RenameOrbit(ctx, orbit, ad.Account.ID, "  Новое имя ")
	if err != nil || o.Name != "Новое имя" {
		t.Fatalf("admin rename: %+v %v", o, err)
	}
	if _, err := s.RenameOrbit(ctx, orbit, ed.Account.ID, "Nope"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("editor rename: %v", err)
	}
	var ve *ValidationError
	if _, err := s.RenameOrbit(ctx, orbit, ann.Account.ID, "   "); !errors.As(err, &ve) || ve.Reason != "required" {
		t.Fatalf("blank name: %v", err)
	}
	if _, err := s.RenameOrbit(ctx, orbit, ann.Account.ID, strings.Repeat("я", 101)); !errors.As(err, &ve) || ve.Reason != "too_long" {
		t.Fatalf("long name: %v", err)
	}
	if got := auditActions(t, s, orbit); !contains(got, "orbit.rename") {
		t.Fatalf("no audit entry: %v", got)
	}
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func TestDeleteOrbitNeedsOwnerAndName(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	ann := register(t, s, "ann@example.com")
	orbit := orbitOf(t, s, ann.Account.ID)
	ad := joinAs(t, s, orbit, ann.Account.ID, "ad@example.com", "admin")
	// Rows the cascade has to take along: a role, a cache row.
	if _, err := s.CreateRole(ctx, orbit, ann.Account.ID, RoleInput{Name: "Аналитик", Base: RoleViewer}); err != nil {
		t.Fatal(err)
	}
	s.db.W.Exec(`INSERT INTO embedding_cache(orbit_id, model_key, hash, vec, scale, created_at) VALUES (?, 'm', 'h', x'00', 1, 0)`, orbit)

	if err := s.DeleteOrbit(ctx, orbit, ad.Account.ID, "Ann"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("admin delete: %v", err)
	}
	var ve *ValidationError
	if err := s.DeleteOrbit(ctx, orbit, ann.Account.ID, "ann"); !errors.As(err, &ve) || ve.Field != "confirm" {
		t.Fatalf("wrong name: %v", err)
	}
	if err := s.DeleteOrbit(ctx, orbit, ann.Account.ID, "Ann"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`SELECT COUNT(*) FROM orbits WHERE id = ?`, `SELECT COUNT(*) FROM orbit_members WHERE orbit_id = ?`, `SELECT COUNT(*) FROM orbit_roles WHERE orbit_id = ?`,
		`SELECT COUNT(*) FROM orbit_invites WHERE orbit_id = ?`, `SELECT COUNT(*) FROM secrets_keys WHERE orbit_id = ?`, `SELECT COUNT(*) FROM embedding_cache WHERE orbit_id = ?`,
		`SELECT COUNT(*) FROM audit_log WHERE orbit_id = ?`,
	} {
		var n int
		if err := s.db.R.QueryRow(q, orbit).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s: %d %v", q, n, err)
		}
	}
	// The accounts stay, with no orbit left, and a record of the deletion.
	if orbits, err := s.ListOrbits(ctx, ann.Account.ID); err != nil || len(orbits) != 0 {
		t.Fatalf("orbits after delete: %v %v", orbits, err)
	}
	var n int
	s.db.R.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'orbit.delete' AND actor_id = ?`, ann.Account.ID).Scan(&n)
	if n != 1 {
		t.Fatalf("deletion record: %d", n)
	}
	if err := s.DeleteOrbit(ctx, orbit, ann.Account.ID, "Ann"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestTransferOwnership(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	ann := register(t, s, "ann@example.com")
	orbit := orbitOf(t, s, ann.Account.ID)
	bob := joinAs(t, s, orbit, ann.Account.ID, "bob@example.com", "editor")
	cy := joinAs(t, s, orbit, ann.Account.ID, "cy@example.com", "viewer")
	stranger := register(t, s, "x@example.com")
	role, err := s.CreateRole(ctx, orbit, ann.Account.ID, RoleInput{Name: "Узкая", Base: RoleEditor})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AssignRole(ctx, orbit, ann.Account.ID, bob.Account.ID, role.ID); err != nil {
		t.Fatal(err)
	}

	if err := s.TransferOwnership(ctx, orbit, bob.Account.ID, cy.Account.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-owner transfer: %v", err)
	}
	if err := s.TransferOwnership(ctx, orbit, ann.Account.ID, stranger.Account.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("transfer to a non-member: %v", err)
	}
	var ve *ValidationError
	if err := s.TransferOwnership(ctx, orbit, ann.Account.ID, ann.Account.ID); !errors.As(err, &ve) {
		t.Fatalf("transfer to self: %v", err)
	}
	if err := s.TransferOwnership(ctx, orbit, ann.Account.ID, bob.Account.ID); err != nil {
		t.Fatal(err)
	}
	for acc, want := range map[string]string{ann.Account.ID: RoleAdmin, bob.Account.ID: RoleOwner, cy.Account.ID: RoleViewer} {
		if got, _ := s.Role(ctx, orbit, acc); got != want {
			t.Fatalf("role of %s: %s, want %s", acc, got, want)
		}
	}
	if cr, err := s.MemberRole(ctx, orbit, bob.Account.ID); err != nil || cr != nil {
		t.Fatalf("new owner keeps custom role: %v %v", cr, err)
	}
	// The old owner is now an admin and may leave; the new owner may not be removed by them.
	if err := s.RemoveMember(ctx, orbit, ann.Account.ID, bob.Account.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("admin removing the owner: %v", err)
	}
	if err := s.RemoveMember(ctx, orbit, ann.Account.ID, ann.Account.ID); err != nil {
		t.Fatalf("old owner leaving: %v", err)
	}
	if !contains(auditActions(t, s, orbit), "orbit.transfer") {
		t.Fatal("no audit entry")
	}
}
