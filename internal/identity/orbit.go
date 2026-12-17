package identity

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// RenameOrbit changes an orbit's name. Admins and owners only; the name follows
// the same rules as when the orbit was created.
func (s *Service) RenameOrbit(ctx context.Context, orbitID, actorID, name string) (*Orbit, error) {
	name, err := cleanName("name", name, 100)
	if err != nil {
		return nil, err
	}
	role, err := s.Role(ctx, orbitID, actorID)
	if err != nil {
		return nil, err
	}
	if rank[role] < rank[RoleAdmin] {
		return nil, ErrForbidden
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE orbits SET name = ? WHERE id = ?`, name, orbitID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return audit(ctx, tx, orbitID, actorID, "orbit.rename", name, s.now().UnixMilli())
	})
	if err != nil {
		return nil, err
	}
	return s.GetOrbit(ctx, orbitID, actorID)
}

// orbitOwnedTables hold an orbit_id without a foreign key (the audit trail, and
// the embedding and Q&A caches), so deleting the orbit must clear them itself.
// A store test lists every other table with an orbit_id and fails when one is
// not reached by a cascade.
var orbitOwnedTables = []string{"audit_log", "embedding_cache", "qa_cache"}

// DeleteOrbit removes an orbit and, through ON DELETE CASCADE, everything that
// belongs to it. Only an owner may, and only by typing the orbit's name. The
// orbit's own audit trail goes with it; one account-level record of the
// deletion stays. Files in blob storage are the caller's to clean up afterwards
// (httpapi deleteOrbit does, best effort, once this has committed).
//
// Deletion rule: nothing may keep pointing at what is deleted here. Tables
// with one kind of parent have ON DELETE CASCADE; columns that name an app
// (an assistant or a flow) are cleared by delete triggers (migrations 0011,
// 0110); files in blob storage are removed by the caller after the commit.
// storetest.Leftovers checks the whole schema for this.
func (s *Service) DeleteOrbit(ctx context.Context, orbitID, actorID, confirm string) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var role, name string
		err := tx.QueryRowContext(ctx, `SELECT m.role, o.name FROM orbit_members m JOIN orbits o ON o.id = m.orbit_id
			WHERE m.orbit_id = ? AND m.account_id = ?`, orbitID, actorID).Scan(&role, &name)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrForbidden
		}
		if err != nil {
			return err
		}
		if role != RoleOwner {
			return ErrForbidden
		}
		if strings.TrimSpace(confirm) != name {
			return &ValidationError{"confirm", "mismatch", "type the orbit's name to confirm"}
		}
		// The tables with an orbit_id and no foreign key to cascade from.
		for _, table := range orbitOwnedTables {
			//nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE orbit_id = ?`, orbitID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM orbits WHERE id = ?`, orbitID); err != nil {
			return err
		}
		return audit(ctx, tx, "", actorID, "orbit.delete", name+" ("+orbitID+")", s.now().UnixMilli())
	})
}

// TransferOwnership makes targetID the owner and the current owner an admin, in
// one transaction. The target must be a member; a custom role they hold is
// cleared (an owner cannot be narrowed). Only an owner may.
func (s *Service) TransferOwnership(ctx context.Context, orbitID, actorID, targetID string) error {
	if actorID == targetID {
		return &ValidationError{"account_id", "invalid", "choose another member"}
	}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		actorRole, _, err := rolesTx(ctx, tx, orbitID, actorID, actorID)
		if err != nil {
			return err
		}
		if actorRole != RoleOwner {
			return ErrForbidden
		}
		var one int
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM orbit_members WHERE orbit_id = ? AND account_id = ?`, orbitID, targetID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE orbit_members SET role = ?, custom_role_id = NULL, role_before_custom = NULL WHERE orbit_id = ? AND account_id = ?`,
			RoleOwner, orbitID, targetID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE orbit_members SET role = ?, custom_role_id = NULL, role_before_custom = NULL WHERE orbit_id = ? AND account_id = ?`,
			RoleAdmin, orbitID, actorID); err != nil {
			return err
		}
		return audit(ctx, tx, orbitID, actorID, "orbit.transfer", targetID, s.now().UnixMilli())
	})
	if err == nil {
		s.bumpRoles(orbitID)
	}
	return err
}
