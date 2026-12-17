package identity

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var (
	ErrInviteInvalid       = errors.New("invite is invalid, expired or already used")
	ErrInviteEmailMismatch = errors.New("invite was sent to a different email")
	ErrAlreadyMember       = errors.New("already a member of this orbit")
	ErrLastOwner           = errors.New("an orbit must keep at least one owner")
)

// InviteTTL is how long an invite link stays valid.
const InviteTTL = 7 * 24 * time.Hour

// rank orders roles; a member can only manage members ranked strictly below them.
var rank = map[string]int{RoleViewer: 1, RoleEditor: 2, RoleAdmin: 3, RoleOwner: 4}

// Invite is a pending invitation (the token itself is only returned once, on creation).
type Invite struct {
	ID        string    `json:"id"`
	OrbitID   string    `json:"orbit_id"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	InvitedBy string    `json:"invited_by"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}

// InvitePreview is what the invite page shows before the invite is accepted.
type InvitePreview struct {
	OrbitName   string    `json:"orbit_name"`
	InviterName string    `json:"inviter_name"`
	Email       string    `json:"email"`
	Role        string    `json:"role"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// canAssign reports whether a member with actorRole may grant role.
func canAssign(actorRole, role string) bool {
	r, ok := rank[role]
	return ok && role != RoleOwner && r < rank[actorRole] && rank[actorRole] >= rank[RoleAdmin]
}

// CreateInvite invites email to orbitID with role. Owners can invite admins;
// admins can invite editors and viewers. A newer invite replaces an older pending one.
func (s *Service) CreateInvite(ctx context.Context, orbitID, actorID, email, role string) (*Invite, string, error) {
	return s.createInvite(ctx, orbitID, actorID, email, role, "invite.create")
}

// PendingInvite returns one pending invite of the orbit; admins and owners only.
func (s *Service) PendingInvite(ctx context.Context, orbitID, actorID, inviteID string) (*Invite, error) {
	role, err := s.Role(ctx, orbitID, actorID)
	if err != nil {
		return nil, err
	}
	if rank[role] < rank[RoleAdmin] {
		return nil, ErrForbidden
	}
	inv := Invite{ID: inviteID, OrbitID: orbitID}
	var exp, created int64
	err = s.db.R.QueryRowContext(ctx, `SELECT email, role, invited_by, expires_at, created_at FROM orbit_invites
		WHERE id = ? AND orbit_id = ? AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > ?`,
		inviteID, orbitID, s.now().UnixMilli()).Scan(&inv.Email, &inv.Role, &inv.InvitedBy, &exp, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	inv.ExpiresAt, inv.CreatedAt = time.UnixMilli(exp), time.UnixMilli(created)
	return &inv, nil
}

// ResendInvite replaces a pending invite with a fresh one for the same email
// and role (new link, new 7 days) and returns the new invite and its token.
// Only the hash of a token is kept, so the old link cannot be sent again; it
// stops working. ErrNotFound when the invite is not pending in this orbit.
func (s *Service) ResendInvite(ctx context.Context, orbitID, actorID, inviteID string) (*Invite, string, error) {
	role, err := s.Role(ctx, orbitID, actorID)
	if err != nil {
		return nil, "", err
	}
	if rank[role] < rank[RoleAdmin] {
		return nil, "", ErrForbidden
	}
	var email, inviteRole string
	err = s.db.R.QueryRowContext(ctx, `SELECT email, role FROM orbit_invites
		WHERE id = ? AND orbit_id = ? AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > ?`,
		inviteID, orbitID, s.now().UnixMilli()).Scan(&email, &inviteRole)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	return s.createInvite(ctx, orbitID, actorID, email, inviteRole, "invite.resend")
}

func (s *Service) createInvite(ctx context.Context, orbitID, actorID, email, role, action string) (*Invite, string, error) {
	email, err := normalizeEmail(email)
	if err != nil {
		return nil, "", err
	}
	actorRole, err := s.Role(ctx, orbitID, actorID)
	if err != nil {
		return nil, "", err
	}
	if _, ok := rank[role]; !ok || role == RoleOwner {
		return nil, "", &ValidationError{"role", "invalid", "role must be admin, editor or viewer"}
	}
	if !canAssign(actorRole, role) {
		return nil, "", ErrForbidden
	}
	token, hash, err := newOpaqueToken()
	if err != nil {
		return nil, "", err
	}
	now := s.now()
	inv := &Invite{ID: newID(), OrbitID: orbitID, Email: email, Role: role, InvitedBy: actorID,
		ExpiresAt: now.Add(InviteTTL).Truncate(time.Millisecond), CreatedAt: now.Truncate(time.Millisecond)}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM orbit_members m JOIN accounts a ON a.id = m.account_id
			WHERE m.orbit_id = ? AND a.email = ?`, orbitID, email).Scan(&exists); err != nil {
			return err
		}
		if exists > 0 {
			return ErrAlreadyMember
		}
		ms := now.UnixMilli()
		if _, err := tx.ExecContext(ctx, `UPDATE orbit_invites SET revoked_at = ?
			WHERE orbit_id = ? AND email = ? AND accepted_at IS NULL AND revoked_at IS NULL`, ms, orbitID, email); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO orbit_invites(id, orbit_id, email, role, token_hash, invited_by, expires_at, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, inv.ID, orbitID, email, role, hash, actorID, inv.ExpiresAt.UnixMilli(), ms); err != nil {
			return err
		}
		return audit(ctx, tx, orbitID, actorID, action, email, ms)
	})
	if err != nil {
		return nil, "", err
	}
	return inv, token, nil
}

// ListInvites returns pending invites; admins and owners only.
func (s *Service) ListInvites(ctx context.Context, orbitID, actorID string) ([]Invite, error) {
	role, err := s.Role(ctx, orbitID, actorID)
	if err != nil {
		return nil, err
	}
	if rank[role] < rank[RoleAdmin] {
		return nil, ErrForbidden
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, email, role, invited_by, expires_at, created_at FROM orbit_invites
		WHERE orbit_id = ? AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > ? ORDER BY created_at`,
		orbitID, s.now().UnixMilli())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Invite{}
	for rows.Next() {
		inv := Invite{OrbitID: orbitID}
		var exp, created int64
		if err := rows.Scan(&inv.ID, &inv.Email, &inv.Role, &inv.InvitedBy, &exp, &created); err != nil {
			return nil, err
		}
		inv.ExpiresAt, inv.CreatedAt = time.UnixMilli(exp), time.UnixMilli(created)
		out = append(out, inv)
	}
	return out, rows.Err()
}

// RevokeInvite cancels a pending invite.
func (s *Service) RevokeInvite(ctx context.Context, orbitID, actorID, inviteID string) error {
	role, err := s.Role(ctx, orbitID, actorID)
	if err != nil {
		return err
	}
	if rank[role] < rank[RoleAdmin] {
		return ErrForbidden
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		ms := s.now().UnixMilli()
		res, err := tx.ExecContext(ctx, `UPDATE orbit_invites SET revoked_at = ?
			WHERE id = ? AND orbit_id = ? AND accepted_at IS NULL AND revoked_at IS NULL`, ms, inviteID, orbitID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return audit(ctx, tx, orbitID, actorID, "invite.revoke", inviteID, ms)
	})
}

type inviteRow struct {
	id, orbitID, email, role string
	invitedBy                string
	expires                  int64
}

func (s *Service) pendingInvite(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, token string) (*inviteRow, error) {
	var r inviteRow
	var accepted, revoked sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT id, orbit_id, email, role, invited_by, expires_at, accepted_at, revoked_at FROM orbit_invites WHERE token_hash = ?`,
		hashToken(token)).Scan(&r.id, &r.orbitID, &r.email, &r.role, &r.invitedBy, &r.expires, &accepted, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInviteInvalid
	}
	if err != nil {
		return nil, err
	}
	if accepted.Valid || revoked.Valid || r.expires < s.now().UnixMilli() {
		return nil, ErrInviteInvalid
	}
	// An invite is only as good as the power of whoever sent it: if they have
	// left, or no longer outrank the role they offered, it is dead.
	var inviterRole string
	err = q.QueryRowContext(ctx, `SELECT role FROM orbit_members WHERE orbit_id = ? AND account_id = ?`, r.orbitID, r.invitedBy).Scan(&inviterRole)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !canAssign(inviterRole, r.role)) {
		return nil, ErrInviteInvalid
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// PreviewInvite describes a pending invite to whoever holds the link.
func (s *Service) PreviewInvite(ctx context.Context, token string) (*InvitePreview, error) {
	r, err := s.pendingInvite(ctx, s.db.R, token)
	if err != nil {
		return nil, err
	}
	p := &InvitePreview{Email: r.email, Role: r.role, ExpiresAt: time.UnixMilli(r.expires)}
	err = s.db.R.QueryRowContext(ctx, `SELECT o.name, a.name FROM orbit_invites i
		JOIN orbits o ON o.id = i.orbit_id JOIN accounts a ON a.id = i.invited_by WHERE i.id = ?`, r.id).Scan(&p.OrbitName, &p.InviterName)
	if err != nil {
		return nil, err
	}
	return p, nil
}

// AcceptInvite adds accountID to the invite's orbit. The account email must match the invite.
func (s *Service) AcceptInvite(ctx context.Context, token, accountID string) (*Orbit, *Member, error) {
	var orbitID string
	var member *Member
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		member = nil // the transaction may run again
		r, err := s.pendingInvite(ctx, tx, token)
		if err != nil {
			return err
		}
		acc, err := accountTx(ctx, tx, accountID)
		if err != nil {
			return err
		}
		if acc.Email != r.email {
			return ErrInviteEmailMismatch
		}
		ms := s.now().UnixMilli()
		if _, err := tx.ExecContext(ctx, `UPDATE orbit_invites SET accepted_at = ? WHERE id = ?`, ms, r.id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO orbit_members(orbit_id, account_id, role, joined_at) VALUES (?, ?, ?, ?)
			ON CONFLICT(orbit_id, account_id) DO NOTHING`, r.orbitID, accountID, r.role, ms)
		if err != nil {
			return err
		}
		orbitID = r.orbitID
		if n, _ := res.RowsAffected(); n > 0 {
			member = &Member{AccountID: acc.ID, Email: acc.Email, Name: acc.Name, Role: r.role, JoinedAt: time.UnixMilli(ms)}
		}
		return audit(ctx, tx, r.orbitID, accountID, "invite.accept", r.id, ms)
	})
	if err != nil {
		return nil, nil, err
	}
	o, err := s.GetOrbit(ctx, orbitID, accountID)
	return o, member, err
}

// ChangeRole sets targetID's role. The actor must outrank both the target's
// current role and the new role; nobody changes their own role.
func (s *Service) ChangeRole(ctx context.Context, orbitID, actorID, targetID, role string) error {
	if actorID == targetID {
		return ErrForbidden
	}
	if _, ok := rank[role]; !ok || role == RoleOwner {
		return &ValidationError{"role", "invalid", "role must be admin, editor or viewer"}
	}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		actorRole, targetRole, err := rolesTx(ctx, tx, orbitID, actorID, targetID)
		if err != nil {
			return err
		}
		if rank[targetRole] >= rank[actorRole] || !canAssign(actorRole, role) {
			return ErrForbidden
		}
		ms := s.now().UnixMilli()
		if _, err := tx.ExecContext(ctx, `UPDATE orbit_members SET role = ?, custom_role_id = NULL, role_before_custom = NULL WHERE orbit_id = ? AND account_id = ?`, role, orbitID, targetID); err != nil {
			return err
		}
		if rank[role] < rank[RoleAdmin] {
			if err := revokeInvitesBy(ctx, tx, orbitID, targetID, ms); err != nil {
				return err
			}
		}
		return audit(ctx, tx, orbitID, actorID, "member.role", targetID+":"+role, ms)
	})
	if err == nil {
		s.bumpRoles(orbitID)
	}
	return err
}

// RemoveMember removes targetID from the orbit. Members may leave on their own;
// removing someone else requires outranking them. The last owner cannot leave.
func (s *Service) RemoveMember(ctx context.Context, orbitID, actorID, targetID string) error {
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		actorRole, targetRole, err := rolesTx(ctx, tx, orbitID, actorID, targetID)
		if err != nil {
			return err
		}
		if actorID != targetID && (rank[targetRole] >= rank[actorRole] || rank[actorRole] < rank[RoleAdmin]) {
			return ErrForbidden
		}
		if targetRole == RoleOwner {
			var owners int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM orbit_members WHERE orbit_id = ? AND role = 'owner'`, orbitID).Scan(&owners); err != nil {
				return err
			}
			if owners <= 1 {
				return ErrLastOwner
			}
		}
		ms := s.now().UnixMilli()
		if _, err := tx.ExecContext(ctx, `DELETE FROM orbit_members WHERE orbit_id = ? AND account_id = ?`, orbitID, targetID); err != nil {
			return err
		}
		if err := revokeInvitesBy(ctx, tx, orbitID, targetID, ms); err != nil {
			return err
		}
		return audit(ctx, tx, orbitID, actorID, "member.remove", targetID, ms)
	})
	if err == nil {
		s.bumpRoles(orbitID)
	}
	return err
}

// revokeInvitesBy cancels the pending invites a member sent, when they leave or
// lose the right to invite.
func revokeInvitesBy(ctx context.Context, tx *sql.Tx, orbitID, accountID string, ms int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE orbit_invites SET revoked_at = ?
		WHERE orbit_id = ? AND invited_by = ? AND accepted_at IS NULL AND revoked_at IS NULL`, ms, orbitID, accountID)
	return err
}

func rolesTx(ctx context.Context, tx *sql.Tx, orbitID, actorID, targetID string) (actor, target string, err error) {
	err = tx.QueryRowContext(ctx, `SELECT role FROM orbit_members WHERE orbit_id = ? AND account_id = ?`, orbitID, actorID).Scan(&actor)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrForbidden
	}
	if err != nil {
		return "", "", err
	}
	err = tx.QueryRowContext(ctx, `SELECT role FROM orbit_members WHERE orbit_id = ? AND account_id = ?`, orbitID, targetID).Scan(&target)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrNotFound
	}
	return actor, target, err
}

// InviteOrbit returns the orbit a pending invite leads to, so a plan's seat
// limit can be checked before the invite is accepted.
func (s *Service) InviteOrbit(ctx context.Context, token string) (string, error) {
	r, err := s.pendingInvite(ctx, s.db.R, token)
	if err != nil {
		return "", err
	}
	return r.orbitID, nil
}
