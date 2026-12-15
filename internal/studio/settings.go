package studio

import (
	"context"
	"database/sql"
	"errors"

	"mercury/internal/identity"
)

// ErrLocalOnly is returned when a local-only orbit would send data to a cloud provider.
var ErrLocalOnly = errors.New("this orbit only allows providers in the local network")

// Settings are orbit-wide switches.
type Settings struct {
	// LocalOnly keeps every prompt inside the local network: only providers
	// such as Ollama or LM Studio may be used.
	LocalOnly bool `json:"local_only"`
	// The model new assistants start with.
	DefaultCredentialID string `json:"default_credential_id"`
	DefaultModel        string `json:"default_model"`
}

// GetSettings returns the orbit's settings. Any member may read them.
func (s *Service) GetSettings(ctx context.Context, orbitID, actor string) (*Settings, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	return s.settings(ctx, orbitID)
}

// UpdateSettings replaces the orbit's settings. Admins and owners only.
// While local-only is on, assistants that use cloud providers stop answering.
func (s *Service) UpdateSettings(ctx context.Context, orbitID, actor string, in Settings) (*Settings, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, err
	}
	var err error
	if in.DefaultModel, err = cleanText("default_model", in.DefaultModel, 0, 200); err != nil {
		return nil, err
	}
	var cred any
	if in.DefaultCredentialID != "" {
		if _, err := s.credential(ctx, orbitID, in.DefaultCredentialID); err != nil {
			return nil, validation("default_credential_id", "invalid", "unknown provider")
		}
		cred = in.DefaultCredentialID
	} else {
		in.DefaultModel = ""
	}
	_, err = s.db.W.ExecContext(ctx, `INSERT INTO orbit_settings(orbit_id, local_only, default_credential_id, default_model, updated_by, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (orbit_id) DO UPDATE SET local_only = excluded.local_only, default_credential_id = excluded.default_credential_id,
			default_model = excluded.default_model, updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
		orbitID, in.LocalOnly, cred, in.DefaultModel, actor, s.now().UnixMilli())
	if err != nil {
		return nil, err
	}
	return &in, nil
}

func (s *Service) settings(ctx context.Context, orbitID string) (*Settings, error) {
	var st Settings
	var cred sql.NullString
	err := s.db.R.QueryRowContext(ctx, `SELECT local_only, default_credential_id, default_model FROM orbit_settings WHERE orbit_id = ?`,
		orbitID).Scan(&st.LocalOnly, &cred, &st.DefaultModel)
	if errors.Is(err, sql.ErrNoRows) {
		return &st, nil
	}
	if err != nil {
		return nil, err
	}
	if st.DefaultCredentialID = cred.String; !cred.Valid {
		st.DefaultModel = "" // the provider was disconnected
	}
	return &st, nil
}

func (s *Service) localOnly(ctx context.Context, orbitID string) (bool, error) {
	st, err := s.settings(ctx, orbitID)
	if err != nil {
		return false, err
	}
	return st.LocalOnly, nil
}
