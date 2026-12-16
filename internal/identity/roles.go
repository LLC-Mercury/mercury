package identity

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Custom roles are an overlay on the four fixed roles. A custom role names a
// base role (what the services check, so it is stored in orbit_members.role)
// and says, per area of the console, how much of that the member may still
// use. The overlay is enforced by the HTTP layer and can only take
// permissions away.

// Areas of the console a custom role grades.
const (
	AreaAssistants = "assistants"
	AreaFlows      = "flows"
	AreaLibraries  = "libraries"
	AreaTools      = "tools"
	AreaLaunch     = "launch"
	AreaSpend      = "spend"
	AreaMembers    = "members"
	AreaSettings   = "settings"
)

// Areas lists every area, in the order the console shows them.
var Areas = []string{AreaAssistants, AreaFlows, AreaLibraries, AreaTools, AreaLaunch, AreaSpend, AreaMembers, AreaSettings}

// Access levels of an area.
const (
	AccessNone = "none"
	AccessView = "view"
	AccessEdit = "edit"
)

// ScopedAreas are the areas that accept a per-item allow-list.
var ScopedAreas = []string{AreaAssistants, AreaFlows, AreaLibraries}

const (
	maxRoles       = 50
	maxRoleItems   = 500
	maxRoleNameLen = 60
)

var (
	ErrRoleNameTaken = errors.New("a role with this name already exists")
	ErrTooManyRoles  = errors.New("too many custom roles")
)

// CustomRole is a named base role with per-area access.
type CustomRole struct {
	ID      string `json:"id"`
	OrbitID string `json:"orbit_id,omitempty"`
	Name    string `json:"name"`
	Base    string `json:"base_role"`
	// Access maps every area to none, view or edit.
	Access map[string]string `json:"access"`
	// Only restricts assistants, flows or libraries to the listed items; an
	// area without an entry shows all of them.
	Only      map[string][]string `json:"only,omitempty"`
	Members   int                 `json:"members"`
	CreatedAt time.Time           `json:"created_at"`
	UpdatedAt time.Time           `json:"updated_at"`
}

// Level returns the role's access to area.
func (r *CustomRole) Level(area string) string {
	if l, ok := r.Access[area]; ok {
		return l
	}
	return AccessNone
}

// RoleInput is the editable part of a custom role.
type RoleInput struct {
	Name   string              `json:"name"`
	Base   string              `json:"base_role"`
	Access map[string]string   `json:"access"`
	Only   map[string][]string `json:"only"`
}

func levelRank(l string) int {
	switch l {
	case AccessView:
		return 1
	case AccessEdit:
		return 2
	}
	return 0
}

// AtLeast reports whether the role's access to area reaches level.
func (r *CustomRole) AtLeast(area, level string) bool {
	return levelRank(r.Level(area)) >= levelRank(level)
}

func validArea(a string) bool {
	for _, x := range Areas {
		if x == a {
			return true
		}
	}
	return false
}

func validScoped(a string) bool {
	for _, x := range ScopedAreas {
		if x == a {
			return true
		}
	}
	return false
}

// clean validates in and returns the normalised role: every area present, edit
// capped by the base role, empty allow-lists dropped.
func (in RoleInput) clean() (RoleInput, error) {
	name, err := cleanName("name", in.Name, maxRoleNameLen)
	if err != nil {
		return in, err
	}
	out := RoleInput{Name: name, Base: in.Base, Access: map[string]string{}, Only: map[string][]string{}}
	if r, ok := rank[in.Base]; !ok || in.Base == RoleOwner || r == 0 {
		return in, &ValidationError{"base_role", "invalid", "base role must be admin, editor or viewer"}
	}
	for a, l := range in.Access {
		if !validArea(a) {
			return in, &ValidationError{"access", "invalid", "unknown area " + a}
		}
		if l != AccessNone && l != AccessView && l != AccessEdit {
			return in, &ValidationError{"access", "invalid", "level must be none, view or edit"}
		}
		if l == AccessEdit && in.Base == RoleViewer {
			return in, &ValidationError{"access", "invalid", "a viewer-based role cannot edit"}
		}
	}
	for _, a := range Areas {
		l := in.Access[a]
		if l == "" {
			l = AccessNone
		}
		out.Access[a] = l
	}
	for a, ids := range in.Only {
		if !validScoped(a) {
			return in, &ValidationError{"only", "invalid", a + " has no item list"}
		}
		if len(ids) == 0 {
			continue
		}
		if len(ids) > maxRoleItems {
			return in, &ValidationError{"only", "too_long", "too many items"}
		}
		seen := map[string]bool{}
		for _, id := range ids {
			id = strings.TrimSpace(id)
			if id == "" || len(id) > 64 {
				return in, &ValidationError{"only", "invalid", "invalid item id"}
			}
			if !seen[id] {
				seen[id] = true
				out.Only[a] = append(out.Only[a], id)
			}
		}
	}
	return out, nil
}

// --- change notification -------------------------------------------------

type versions struct {
	mu sync.Mutex
	m  map[string]*atomic.Uint64
}

func (v *versions) counter(orbitID string) *atomic.Uint64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.m == nil {
		v.m = map[string]*atomic.Uint64{}
	}
	c := v.m[orbitID]
	if c == nil {
		c = new(atomic.Uint64)
		v.m[orbitID] = c
	}
	return c
}

// RolesVersion changes whenever a custom role, an assignment or a member of
// the orbit changes. The HTTP layer caches roles per member and drops the
// entry when this moves.
func (s *Service) RolesVersion(orbitID string) uint64 { return s.rolesVer.counter(orbitID).Load() }

func (s *Service) bumpRoles(orbitID string) { s.rolesVer.counter(orbitID).Add(1) }

// --- queries --------------------------------------------------------------

func scanRole(sc interface{ Scan(...any) error }) (*CustomRole, error) {
	var r CustomRole
	var access, only string
	var c, u int64
	if err := sc.Scan(&r.ID, &r.OrbitID, &r.Name, &r.Base, &access, &only, &c, &u, &r.Members); err != nil {
		return nil, err
	}
	r.Access = map[string]string{}
	_ = json.Unmarshal([]byte(access), &r.Access)
	for _, a := range Areas {
		if r.Access[a] == "" {
			r.Access[a] = AccessNone
		}
	}
	_ = json.Unmarshal([]byte(only), &r.Only)
	r.CreatedAt, r.UpdatedAt = time.UnixMilli(c), time.UnixMilli(u)
	return &r, nil
}

const roleCols = `r.id, r.orbit_id, r.name, r.base_role, r.access_json, r.only_json, r.created_at, r.updated_at,
	(SELECT COUNT(*) FROM orbit_members m WHERE m.custom_role_id = r.id)`

// MemberRole returns the custom role accountID holds in orbitID, or nil when
// they have only their plain base role (or are not a member). It does not
// authorise anything: the HTTP layer uses it to narrow what a member may do.
func (s *Service) MemberRole(ctx context.Context, orbitID, accountID string) (*CustomRole, error) {
	row := s.db.R.QueryRowContext(ctx, `SELECT `+roleCols+` FROM orbit_roles r
		JOIN orbit_members m ON m.custom_role_id = r.id WHERE m.orbit_id = ? AND m.account_id = ?`, orbitID, accountID)
	r, err := scanRole(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

func (s *Service) requireAdmin(ctx context.Context, orbitID, actorID string) (string, error) {
	role, err := s.Role(ctx, orbitID, actorID)
	if err != nil {
		return "", err
	}
	if rank[role] < rank[RoleAdmin] {
		return "", ErrForbidden
	}
	return role, nil
}

// ListRoles returns the orbit's custom roles; admins and owners only.
func (s *Service) ListRoles(ctx context.Context, orbitID, actorID string) ([]CustomRole, error) {
	if _, err := s.requireAdmin(ctx, orbitID, actorID); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+roleCols+` FROM orbit_roles r WHERE r.orbit_id = ? ORDER BY r.name`, orbitID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CustomRole{}
	for rows.Next() {
		r, err := scanRole(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func roleTx(ctx context.Context, tx *sql.Tx, orbitID, id string) (*CustomRole, error) {
	r, err := scanRole(tx.QueryRowContext(ctx, `SELECT `+roleCols+` FROM orbit_roles r WHERE r.id = ? AND r.orbit_id = ?`, id, orbitID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

func isUnique(err error) bool { return err != nil && strings.Contains(err.Error(), "UNIQUE") }

// nameTaken compares in Go, since SQLite folds case for ASCII only.
func nameTaken(ctx context.Context, tx *sql.Tx, orbitID, name, exceptID string) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM orbit_roles WHERE orbit_id = ? AND id <> ?`, orbitID, exceptID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return false, err
		}
		if strings.EqualFold(n, name) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// CreateRole adds a custom role. The actor must outrank the base role.
func (s *Service) CreateRole(ctx context.Context, orbitID, actorID string, in RoleInput) (*CustomRole, error) {
	actorRole, err := s.requireAdmin(ctx, orbitID, actorID)
	if err != nil {
		return nil, err
	}
	in, err = in.clean()
	if err != nil {
		return nil, err
	}
	if !canAssign(actorRole, in.Base) {
		return nil, ErrForbidden
	}
	id := newID()
	var out *CustomRole
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM orbit_roles WHERE orbit_id = ?`, orbitID).Scan(&n); err != nil {
			return err
		}
		if n >= maxRoles {
			return ErrTooManyRoles
		}
		if taken, err := nameTaken(ctx, tx, orbitID, in.Name, id); err != nil {
			return err
		} else if taken {
			return ErrRoleNameTaken
		}
		ms := s.now().UnixMilli()
		a, _ := json.Marshal(in.Access)
		o, _ := json.Marshal(in.Only)
		if _, err := tx.ExecContext(ctx, `INSERT INTO orbit_roles(id, orbit_id, name, base_role, access_json, only_json, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, orbitID, in.Name, in.Base, string(a), string(o), ms, ms); err != nil {
			if isUnique(err) {
				return ErrRoleNameTaken
			}
			return err
		}
		if err := audit(ctx, tx, orbitID, actorID, "role.create", in.Name, ms); err != nil {
			return err
		}
		out, err = roleTx(ctx, tx, orbitID, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.bumpRoles(orbitID)
	return out, nil
}

// UpdateRole rewrites a custom role. The actor must outrank both the old and
// the new base role. Members of the role move to the new base role.
func (s *Service) UpdateRole(ctx context.Context, orbitID, actorID, roleID string, in RoleInput) (*CustomRole, error) {
	actorRole, err := s.requireAdmin(ctx, orbitID, actorID)
	if err != nil {
		return nil, err
	}
	in, err = in.clean()
	if err != nil {
		return nil, err
	}
	var out *CustomRole
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		old, err := roleTx(ctx, tx, orbitID, roleID)
		if err != nil {
			return err
		}
		if !canAssign(actorRole, old.Base) || !canAssign(actorRole, in.Base) {
			return ErrForbidden
		}
		if taken, err := nameTaken(ctx, tx, orbitID, in.Name, roleID); err != nil {
			return err
		} else if taken {
			return ErrRoleNameTaken
		}
		ms := s.now().UnixMilli()
		a, _ := json.Marshal(in.Access)
		o, _ := json.Marshal(in.Only)
		if _, err := tx.ExecContext(ctx, `UPDATE orbit_roles SET name = ?, base_role = ?, access_json = ?, only_json = ?, updated_at = ? WHERE id = ?`,
			in.Name, in.Base, string(a), string(o), ms, roleID); err != nil {
			if isUnique(err) {
				return ErrRoleNameTaken
			}
			return err
		}
		if old.Base != in.Base {
			if _, err := tx.ExecContext(ctx, `UPDATE orbit_members SET role = ? WHERE orbit_id = ? AND custom_role_id = ?`, in.Base, orbitID, roleID); err != nil {
				return err
			}
			if rank[in.Base] < rank[RoleAdmin] {
				if _, err := tx.ExecContext(ctx, `UPDATE orbit_invites SET revoked_at = ? WHERE orbit_id = ? AND accepted_at IS NULL AND revoked_at IS NULL
					AND invited_by IN (SELECT account_id FROM orbit_members WHERE orbit_id = ? AND custom_role_id = ?)`, ms, orbitID, orbitID, roleID); err != nil {
					return err
				}
			}
		}
		if err := audit(ctx, tx, orbitID, actorID, "role.update", in.Name, ms); err != nil {
			return err
		}
		out, err = roleTx(ctx, tx, orbitID, roleID)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.bumpRoles(orbitID)
	return out, nil
}

// DeleteRole removes a custom role; its members keep their base role.
func (s *Service) DeleteRole(ctx context.Context, orbitID, actorID, roleID string) error {
	actorRole, err := s.requireAdmin(ctx, orbitID, actorID)
	if err != nil {
		return err
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		old, err := roleTx(ctx, tx, orbitID, roleID)
		if err != nil {
			return err
		}
		if !canAssign(actorRole, old.Base) {
			return ErrForbidden
		}
		ms := s.now().UnixMilli()
		if _, err := tx.ExecContext(ctx, `UPDATE orbit_members SET custom_role_id = NULL WHERE orbit_id = ? AND custom_role_id = ?`, orbitID, roleID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM orbit_roles WHERE id = ?`, roleID); err != nil {
			return err
		}
		return audit(ctx, tx, orbitID, actorID, "role.delete", fmt.Sprintf("%s (%d)", old.Name, old.Members), ms)
	})
	if err == nil {
		s.bumpRoles(orbitID)
	}
	return err
}

// AssignRole gives targetID the custom role roleID, or the plain base role
// when roleID is empty. Owners cannot hold a custom role. The actor must
// outrank the target and the role's base role, and cannot change themselves.
// The member's base role becomes the custom role's base (a plain role keeps
// whatever base the member has now).
func (s *Service) AssignRole(ctx context.Context, orbitID, actorID, targetID, roleID string) error {
	if actorID == targetID {
		return ErrForbidden
	}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		actorRole, targetRole, err := rolesTx(ctx, tx, orbitID, actorID, targetID)
		if err != nil {
			return err
		}
		if rank[actorRole] < rank[RoleAdmin] || rank[targetRole] >= rank[actorRole] {
			return ErrForbidden
		}
		ms := s.now().UnixMilli()
		if roleID == "" {
			if _, err := tx.ExecContext(ctx, `UPDATE orbit_members SET custom_role_id = NULL WHERE orbit_id = ? AND account_id = ?`, orbitID, targetID); err != nil {
				return err
			}
			return audit(ctx, tx, orbitID, actorID, "role.assign", targetID+":"+targetRole, ms)
		}
		role, err := roleTx(ctx, tx, orbitID, roleID)
		if err != nil {
			return err
		}
		if !canAssign(actorRole, role.Base) {
			return ErrForbidden
		}
		if _, err := tx.ExecContext(ctx, `UPDATE orbit_members SET role = ?, custom_role_id = ? WHERE orbit_id = ? AND account_id = ?`,
			role.Base, roleID, orbitID, targetID); err != nil {
			return err
		}
		if rank[role.Base] < rank[RoleAdmin] {
			if err := revokeInvitesBy(ctx, tx, orbitID, targetID, ms); err != nil {
				return err
			}
		}
		return audit(ctx, tx, orbitID, actorID, "role.assign", targetID+":"+role.Name, ms)
	})
	if err == nil {
		s.bumpRoles(orbitID)
	}
	return err
}
