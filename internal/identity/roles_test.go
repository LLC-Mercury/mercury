package identity

import (
	"context"
	"errors"
	"testing"
)

func analyst() RoleInput {
	return RoleInput{Name: "Аналитик", Base: RoleViewer, Access: map[string]string{AreaLaunch: AccessView, AreaSpend: AccessView}}
}

func TestRoleAssignmentRules(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	ann := register(t, s, "ann@b.co") // owner
	adm := register(t, s, "adm@b.co")
	ed := register(t, s, "ed@b.co")
	vw := register(t, s, "vw@b.co")
	orbit := firstOrbit(t, s, ann.Account.ID)
	join(t, s, orbit, ann.Account.ID, adm, RoleAdmin)
	join(t, s, orbit, ann.Account.ID, ed, RoleEditor)
	join(t, s, orbit, ann.Account.ID, vw, RoleViewer)

	// Only owners and admins manage roles.
	if _, err := s.CreateRole(ctx, orbit, ed.Account.ID, analyst()); !errors.Is(err, ErrForbidden) {
		t.Fatalf("editor created a role: %v", err)
	}
	if _, err := s.ListRoles(ctx, orbit, vw.Account.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer listed roles: %v", err)
	}

	// A viewer-based role cannot edit; unknown areas and levels are refused.
	for _, bad := range []RoleInput{
		{Name: "x", Base: RoleViewer, Access: map[string]string{AreaFlows: AccessEdit}},
		{Name: "x", Base: RoleEditor, Access: map[string]string{"nope": AccessView}},
		{Name: "x", Base: RoleEditor, Access: map[string]string{AreaFlows: "write"}},
		{Name: "x", Base: RoleOwner},
		{Name: "", Base: RoleEditor},
		{Name: "x", Base: RoleEditor, Only: map[string][]string{AreaSpend: {"a"}}},
	} {
		var ve *ValidationError
		if _, err := s.CreateRole(ctx, orbit, ann.Account.ID, bad); !errors.As(err, &ve) {
			t.Fatalf("%+v accepted: %v", bad, err)
		}
	}

	role, err := s.CreateRole(ctx, orbit, ann.Account.ID, analyst())
	if err != nil {
		t.Fatal(err)
	}
	if role.Level(AreaLaunch) != AccessView || role.Level(AreaAssistants) != AccessNone || role.Base != RoleViewer {
		t.Fatalf("role %+v", role)
	}
	if _, err := s.CreateRole(ctx, orbit, ann.Account.ID, analyst()); !errors.Is(err, ErrRoleNameTaken) {
		t.Fatalf("duplicate name: %v", err)
	}

	// An admin may not make or hand out a role whose base is not below admin.
	if _, err := s.CreateRole(ctx, orbit, adm.Account.ID, RoleInput{Name: "Тимлид", Base: RoleAdmin}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("admin made an admin-based role: %v", err)
	}
	lead, err := s.CreateRole(ctx, orbit, ann.Account.ID, RoleInput{Name: "Тимлид", Base: RoleAdmin, Access: map[string]string{AreaMembers: AccessEdit}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AssignRole(ctx, orbit, adm.Account.ID, ed.Account.ID, lead.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("admin assigned an admin-based role: %v", err)
	}
	if _, err := s.UpdateRole(ctx, orbit, adm.Account.ID, lead.ID, RoleInput{Name: "Тимлид", Base: RoleEditor}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("admin edited an admin-based role: %v", err)
	}
	if err := s.DeleteRole(ctx, orbit, adm.Account.ID, lead.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("admin deleted an admin-based role: %v", err)
	}

	// Owners never hold a custom role; nobody changes their own; peers are off limits.
	if err := s.AssignRole(ctx, orbit, adm.Account.ID, ann.Account.ID, role.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("assigned to the owner: %v", err)
	}
	if err := s.AssignRole(ctx, orbit, ann.Account.ID, ann.Account.ID, role.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("self assign: %v", err)
	}
	if err := s.AssignRole(ctx, orbit, ed.Account.ID, vw.Account.ID, role.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("editor assigned: %v", err)
	}
	if err := s.AssignRole(ctx, orbit, ann.Account.ID, vw.Account.ID, "no-such-role"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing role: %v", err)
	}

	// An admin assigns a viewer-based role to an editor: the base role follows.
	v0 := s.RolesVersion(orbit)
	if err := s.AssignRole(ctx, orbit, adm.Account.ID, ed.Account.ID, role.ID); err != nil {
		t.Fatal(err)
	}
	if s.RolesVersion(orbit) == v0 {
		t.Fatal("roles version did not move on assignment")
	}
	if r, _ := s.Role(ctx, orbit, ed.Account.ID); r != RoleViewer {
		t.Fatalf("base role after assignment: %s", r)
	}
	got, err := s.MemberRole(ctx, orbit, ed.Account.ID)
	if err != nil || got == nil || got.ID != role.ID || got.Members != 1 {
		t.Fatalf("member role %+v %v", got, err)
	}
	if got, _ := s.MemberRole(ctx, orbit, vw.Account.ID); got != nil {
		t.Fatal("unassigned member has a role")
	}
	ms, _ := s.ListMembers(ctx, orbit, ann.Account.ID)
	for _, m := range ms {
		if m.AccountID == ed.Account.ID && (m.CustomRole == nil || m.CustomRole.Name != "Аналитик" || m.Role != RoleViewer) {
			t.Fatalf("member listing %+v", m)
		}
	}

	// A plain role change drops the custom role.
	if err := s.ChangeRole(ctx, orbit, ann.Account.ID, ed.Account.ID, RoleEditor); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.MemberRole(ctx, orbit, ed.Account.ID); got != nil {
		t.Fatal("custom role survived a plain role change")
	}

	// Changing the base role of a role moves its members; deleting it returns
	// them to the plain base role.
	if err := s.AssignRole(ctx, orbit, ann.Account.ID, vw.Account.ID, role.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateRole(ctx, orbit, ann.Account.ID, role.ID, RoleInput{Name: "Аналитик", Base: RoleEditor, Access: map[string]string{AreaLaunch: AccessEdit}}); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Role(ctx, orbit, vw.Account.ID); r != RoleEditor {
		t.Fatalf("base after role update: %s", r)
	}
	if err := s.DeleteRole(ctx, orbit, ann.Account.ID, role.ID); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Role(ctx, orbit, vw.Account.ID); r != RoleViewer {
		t.Fatalf("base after delete: %s (the role they had before it)", r)
	}
	if got, _ := s.MemberRole(ctx, orbit, vw.Account.ID); got != nil {
		t.Fatal("deleted role still assigned")
	}

	// Everything above is in the audit log.
	page, _, err := s.ListAudit(ctx, orbit, ann.Account.ID, AuditQuery{Action: "role.*", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, e := range page {
		seen[e.Action]++
	}
	if seen["role.create"] != 2 || seen["role.update"] != 1 || seen["role.delete"] != 1 || seen["role.assign"] < 2 {
		t.Fatalf("audit %v", seen)
	}
	for _, e := range page {
		if e.Action == "role.assign" && e.TargetLabel == "" {
			t.Fatalf("assign entry without a label: %+v", e)
		}
	}
}

func roleOf(t *testing.T, s *Service, orbit, id string) string {
	t.Helper()
	r, err := s.Role(context.Background(), orbit, id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func remembered(t *testing.T, s *Service, orbit, id string) string {
	t.Helper()
	var r *string
	if err := s.db.R.QueryRow(`SELECT role_before_custom FROM orbit_members WHERE orbit_id = ? AND account_id = ?`, orbit, id).Scan(&r); err != nil {
		t.Fatal(err)
	}
	if r == nil {
		return ""
	}
	return *r
}

func roleSetup(t *testing.T) (s *Service, orbit string, owner, member *Session) {
	t.Helper()
	s, _ = newTestService(t)
	owner = register(t, s, "own@b.co")
	member = register(t, s, "mem@b.co")
	orbit = firstOrbit(t, s, owner.Account.ID)
	return
}

func TestClearingCustomRoleRestoresTheBaseRole(t *testing.T) {
	ctx := context.Background()
	s, orbit, owner, mem := roleSetup(t)
	join(t, s, orbit, owner.Account.ID, mem, RoleEditor)
	lead, err := s.CreateRole(ctx, orbit, owner.Account.ID, RoleInput{Name: "Lead", Base: RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AssignRole(ctx, orbit, owner.Account.ID, mem.Account.ID, lead.ID); err != nil {
		t.Fatal(err)
	}
	if got := roleOf(t, s, orbit, mem.Account.ID); got != RoleAdmin {
		t.Fatalf("with the role: %s", got)
	}
	if remembered(t, s, orbit, mem.Account.ID) != RoleEditor {
		t.Fatal("the editor role was not remembered")
	}
	if err := s.AssignRole(ctx, orbit, owner.Account.ID, mem.Account.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got := roleOf(t, s, orbit, mem.Account.ID); got != RoleEditor {
		t.Fatalf("after clearing: %s, want editor", got)
	}
	if remembered(t, s, orbit, mem.Account.ID) != "" {
		t.Fatal("the memory must be dropped with the role")
	}
	// The audit entry names the restored role.
	var target string
	if err := s.db.R.QueryRow(`SELECT target FROM audit_log WHERE action = 'role.assign' AND orbit_id = ? ORDER BY created_at DESC, id DESC LIMIT 1`, orbit).Scan(&target); err != nil || target != mem.Account.ID+":editor" {
		t.Fatalf("audit target %q err %v", target, err)
	}
	// Clearing when there is no custom role changes nothing.
	if err := s.AssignRole(ctx, orbit, owner.Account.ID, mem.Account.ID, ""); err != nil || roleOf(t, s, orbit, mem.Account.ID) != RoleEditor {
		t.Fatalf("no-op clear: %v", err)
	}
}

func TestDeletingCustomRoleRestoresTheBaseRole(t *testing.T) {
	ctx := context.Background()
	s, orbit, owner, mem := roleSetup(t)
	join(t, s, orbit, owner.Account.ID, mem, RoleEditor)
	lead, _ := s.CreateRole(ctx, orbit, owner.Account.ID, RoleInput{Name: "Lead", Base: RoleAdmin})
	if err := s.AssignRole(ctx, orbit, owner.Account.ID, mem.Account.ID, lead.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRole(ctx, orbit, owner.Account.ID, lead.ID); err != nil {
		t.Fatal(err)
	}
	if got := roleOf(t, s, orbit, mem.Account.ID); got != RoleEditor {
		t.Fatalf("after deleting: %s, want editor", got)
	}
	var n int
	if err := s.db.R.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'role.restore' AND target = ?`, mem.Account.ID+":editor").Scan(&n); err != nil || n != 1 {
		t.Fatalf("restore audit: %d %v", n, err)
	}
}

func TestEditingCustomRoleBaseKeepsTheMemory(t *testing.T) {
	ctx := context.Background()
	s, orbit, owner, mem := roleSetup(t)
	join(t, s, orbit, owner.Account.ID, mem, RoleViewer)
	r, _ := s.CreateRole(ctx, orbit, owner.Account.ID, RoleInput{Name: "Writer", Base: RoleEditor})
	if err := s.AssignRole(ctx, orbit, owner.Account.ID, mem.Account.ID, r.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateRole(ctx, orbit, owner.Account.ID, r.ID, RoleInput{Name: "Writer", Base: RoleAdmin}); err != nil {
		t.Fatal(err)
	}
	if got := roleOf(t, s, orbit, mem.Account.ID); got != RoleAdmin {
		t.Fatalf("after the edit: %s", got)
	}
	if err := s.AssignRole(ctx, orbit, owner.Account.ID, mem.Account.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got := roleOf(t, s, orbit, mem.Account.ID); got != RoleViewer {
		t.Fatalf("after clearing: %s, want viewer", got)
	}
}

func TestSwitchingCustomRolesKeepsTheFirstMemory(t *testing.T) {
	ctx := context.Background()
	s, orbit, owner, mem := roleSetup(t)
	join(t, s, orbit, owner.Account.ID, mem, RoleViewer)
	a, _ := s.CreateRole(ctx, orbit, owner.Account.ID, RoleInput{Name: "A", Base: RoleAdmin})
	b, _ := s.CreateRole(ctx, orbit, owner.Account.ID, RoleInput{Name: "B", Base: RoleEditor})
	for _, id := range []string{a.ID, b.ID} {
		if err := s.AssignRole(ctx, orbit, owner.Account.ID, mem.Account.ID, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AssignRole(ctx, orbit, owner.Account.ID, mem.Account.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got := roleOf(t, s, orbit, mem.Account.ID); got != RoleViewer {
		t.Fatalf("got %s, want viewer", got)
	}
}

func TestExplicitRoleChangeAndOwnershipTransferDropTheMemory(t *testing.T) {
	ctx := context.Background()
	s, orbit, owner, mem := roleSetup(t)
	join(t, s, orbit, owner.Account.ID, mem, RoleViewer)
	r, _ := s.CreateRole(ctx, orbit, owner.Account.ID, RoleInput{Name: "A", Base: RoleAdmin})
	if err := s.AssignRole(ctx, orbit, owner.Account.ID, mem.Account.ID, r.ID); err != nil {
		t.Fatal(err)
	}
	// An explicit plain role change clears the custom role and the memory.
	if err := s.ChangeRole(ctx, orbit, owner.Account.ID, mem.Account.ID, RoleEditor); err != nil {
		t.Fatal(err)
	}
	if roleOf(t, s, orbit, mem.Account.ID) != RoleEditor || remembered(t, s, orbit, mem.Account.ID) != "" || memberHasRole(t, s, orbit, owner.Account.ID, mem.Account.ID) {
		t.Fatal("explicit change must clear the custom role and the memory")
	}
	// Ownership goes to a member holding a custom role: they become a plain owner.
	if err := s.AssignRole(ctx, orbit, owner.Account.ID, mem.Account.ID, r.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.TransferOwnership(ctx, orbit, owner.Account.ID, mem.Account.ID); err != nil {
		t.Fatal(err)
	}
	if roleOf(t, s, orbit, mem.Account.ID) != RoleOwner || remembered(t, s, orbit, mem.Account.ID) != "" || memberHasRole(t, s, orbit, mem.Account.ID, mem.Account.ID) {
		t.Fatal("the new owner must hold no custom role or memory")
	}
	if roleOf(t, s, orbit, owner.Account.ID) != RoleAdmin {
		t.Fatal("the old owner becomes admin")
	}
}

func memberHasRole(t *testing.T, s *Service, orbit, viewer, target string) bool {
	t.Helper()
	ms, err := s.ListMembers(context.Background(), orbit, viewer)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.AccountID == target {
			return m.CustomRole != nil
		}
	}
	t.Fatal("member not found")
	return false
}

func TestAdminClearingCannotRestoreAboveWhatTheyMayGrant(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestService(t)
	owner := register(t, s, "own@b.co")
	adm := register(t, s, "adm@b.co")
	peer := register(t, s, "peer@b.co")
	orbit := firstOrbit(t, s, owner.Account.ID)
	join(t, s, orbit, owner.Account.ID, adm, RoleAdmin)
	join(t, s, orbit, owner.Account.ID, peer, RoleAdmin)
	low, _ := s.CreateRole(ctx, orbit, owner.Account.ID, RoleInput{Name: "Low", Base: RoleViewer})
	// The owner narrows an admin to a viewer-based role; a fellow admin then clears it.
	if err := s.AssignRole(ctx, orbit, owner.Account.ID, peer.Account.ID, low.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AssignRole(ctx, orbit, adm.Account.ID, peer.Account.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got := roleOf(t, s, orbit, peer.Account.ID); got != RoleEditor {
		t.Fatalf("an admin may not make an admin: got %s, want editor", got)
	}
}

func TestMigrationBackfillsTheMemoryOfExistingHolders(t *testing.T) {
	ctx := context.Background()
	s, orbit, owner, mem := roleSetup(t)
	join(t, s, orbit, owner.Account.ID, mem, RoleEditor)
	r, _ := s.CreateRole(ctx, orbit, owner.Account.ID, RoleInput{Name: "Lead", Base: RoleAdmin})
	// A member who got the role before role_before_custom existed: base is the
	// role's base, no memory.
	if _, err := s.db.W.Exec(`UPDATE orbit_members SET role = 'admin', custom_role_id = ?, role_before_custom = NULL WHERE account_id = ?`, r.ID, mem.Account.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AssignRole(ctx, orbit, owner.Account.ID, mem.Account.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got := roleOf(t, s, orbit, mem.Account.ID); got != RoleAdmin {
		t.Fatalf("with no memory the current role stays: got %s", got)
	}
}
