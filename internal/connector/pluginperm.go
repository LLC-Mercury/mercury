package connector

import (
	"context"
	"database/sql"
	"errors"

	"mercury/internal/identity"
)

// Who may install, update and remove plugins, and who may use plugin
// debugging, is an orbit setting (table plugin_settings). It is enforced here,
// in the service every install path ends in: the file upload, the marketplace
// (one entry or a bundle) and a plain connector create all call UploadPlugin,
// Create, Update or Delete.
const (
	InstallOwners  = "owners"  // only owners
	InstallAdmins  = "admins"  // owners and admins (the default; what plugins needed before the setting)
	InstallEditors = "editors" // everyone who can edit: owners, admins and editors

	DebugAdmins = "admins" // owners and admins may create debug keys
	DebugOff    = "off"    // nobody (the default)
)

// PluginSettings are an orbit's plugin permissions.
type PluginSettings struct {
	InstallPolicy string `json:"install_policy"`
	DebugPolicy   string `json:"debug_policy"`
}

func defaultPluginSettings() PluginSettings {
	return PluginSettings{InstallPolicy: InstallAdmins, DebugPolicy: DebugOff}
}

// PluginSettings returns the orbit's plugin permissions to any member.
func (s *Service) PluginSettings(ctx context.Context, orbitID, actor string) (*PluginSettings, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	set, err := s.pluginSettings(ctx, orbitID)
	return &set, err
}

func (s *Service) pluginSettings(ctx context.Context, orbitID string) (PluginSettings, error) {
	set := defaultPluginSettings()
	err := s.db.R.QueryRowContext(ctx, `SELECT install_policy, debug_policy FROM plugin_settings WHERE orbit_id = ?`, orbitID).
		Scan(&set.InstallPolicy, &set.DebugPolicy)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultPluginSettings(), nil
	}
	return set, err
}

// SetPluginSettings changes the orbit's plugin permissions; only an owner may.
// Lowering the debug policy to off revokes every debug key at once.
func (s *Service) SetPluginSettings(ctx context.Context, orbitID, actor string, in PluginSettings) (*PluginSettings, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleOwner); err != nil {
		return nil, err
	}
	if in.InstallPolicy != InstallOwners && in.InstallPolicy != InstallAdmins && in.InstallPolicy != InstallEditors {
		return nil, validation("install_policy", "invalid", "install_policy is owners, admins or editors")
	}
	if in.DebugPolicy != DebugAdmins && in.DebugPolicy != DebugOff {
		return nil, validation("debug_policy", "invalid", "debug_policy is admins or off")
	}
	_, err := s.db.W.ExecContext(ctx, `INSERT INTO plugin_settings(orbit_id, install_policy, debug_policy, updated_by, updated_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (orbit_id) DO UPDATE SET install_policy = excluded.install_policy, debug_policy = excluded.debug_policy,
		updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
		orbitID, in.InstallPolicy, in.DebugPolicy, actor, s.now().UnixMilli())
	if err != nil {
		return nil, err
	}
	if in.DebugPolicy == DebugOff {
		if _, err := s.db.W.ExecContext(ctx, `UPDATE plugin_debug_keys SET revoked_at = ? WHERE orbit_id = ? AND revoked_at = 0`, s.now().UnixMilli(), orbitID); err != nil {
			return nil, err
		}
		s.purgeDebug(ctx, orbitID)
	}
	return &in, nil
}

// requirePluginManage checks that actor may install, update or remove plugins
// in the orbit under the orbit's policy.
func (s *Service) requirePluginManage(ctx context.Context, orbitID, actor string) error {
	set, err := s.pluginSettings(ctx, orbitID)
	if err != nil {
		return err
	}
	min := identity.RoleAdmin
	switch set.InstallPolicy {
	case InstallOwners:
		min = identity.RoleOwner
	case InstallEditors:
		min = identity.RoleEditor
	}
	return s.require(ctx, orbitID, actor, min)
}

// requireManage is the role check of Create, Update and Delete: a plugin
// follows the orbit's plugin policy, every other kind needs an admin.
func (s *Service) requireManage(ctx context.Context, orbitID, actor, kind string) error {
	if kind == KindPlugin {
		return s.requirePluginManage(ctx, orbitID, actor)
	}
	return s.require(ctx, orbitID, actor, identity.RoleAdmin)
}

// CheckPluginInstall tells whether actor may install plugins in the orbit
// under its policy, without doing anything; the HTTP layer asks before it
// spends time scanning an upload.
func (s *Service) CheckPluginInstall(ctx context.Context, orbitID, actor string) error {
	return s.requirePluginManage(ctx, orbitID, actor)
}
