package flow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"mercury/internal/identity"
)

// EnvInfo is what the console's Environment panel shows: the draft's
// variables, masked, and the system variables.
type EnvInfo struct {
	Env    []EnvVar `json:"env"`
	System []SysVar `json:"system"`
	// Revision is the draft's revision after the last change.
	Revision int `json:"revision"`
}

// Env returns the draft's environment variables, masked, with the system
// variables.
func (s *Service) Env(ctx context.Context, orbitID, actor, id string) (*EnvInfo, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	f, err := s.get(ctx, orbitID, id)
	if err != nil {
		return nil, err
	}
	return &EnvInfo{Env: maskedEnv(f.Graph.Env), System: SystemVariables(), Revision: f.Revision}, nil
}

// SetEnv replaces the draft's environment variables. A secret sent without a
// value keeps the one stored (matched by id, then by name); a secret sent with
// a value replaces it. The draft's revision grows, like for any change.
func (s *Service) SetEnv(ctx context.Context, orbitID, actor, id string, in []EnvVar) (*Flow, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	if in == nil {
		in = []EnvVar{}
	}
	cur, err := s.get(ctx, orbitID, id)
	if err != nil {
		return nil, err
	}
	sealed, err := s.sealEnv(ctx, orbitID, id, in, cur.Graph.Env)
	if err != nil {
		return nil, err
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var raw string
		var rev int
		if err := tx.QueryRowContext(ctx, `SELECT graph_json, revision FROM flows WHERE id = ? AND orbit_id = ?`, id, orbitID).Scan(&raw, &rev); err != nil {
			return err
		}
		g, err := ParseGraph([]byte(raw))
		if err != nil {
			return err
		}
		g.Env = sealed
		b, _ := json.Marshal(g)
		_, err = tx.ExecContext(ctx, `UPDATE flows SET graph_json = ?, revision = revision + 1, updated_by = ?, updated_at = ?
			WHERE id = ? AND orbit_id = ? AND revision = ?`, string(b), actor, s.now().UnixMilli(), id, orbitID, rev)
		return err
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, identity.ErrNotFound
		}
		return nil, err
	}
	return s.pub(ctx, orbitID, id)
}
