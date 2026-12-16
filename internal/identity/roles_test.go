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
	if r, _ := s.Role(ctx, orbit, vw.Account.ID); r != RoleEditor {
		t.Fatalf("base after delete: %s", r)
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
