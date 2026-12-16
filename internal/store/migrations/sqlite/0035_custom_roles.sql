-- Custom roles (RBAC overlay). A custom role is a base role (viewer, editor or
-- admin; what the services check) plus per-area access that can only take
-- permissions away. A member's orbit_members.role always holds the base role,
-- so removing a custom role leaves them with the plain base role.

CREATE TABLE orbit_roles (
    id          TEXT PRIMARY KEY,
    orbit_id    TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    name        TEXT NOT NULL COLLATE NOCASE,
    base_role   TEXT NOT NULL CHECK (base_role IN ('admin', 'editor', 'viewer')),
    access_json TEXT NOT NULL DEFAULT '{}', -- {"assistants":"edit","spend":"view",...}; a missing area is "none"
    only_json   TEXT NOT NULL DEFAULT '{}', -- {"assistants":["id",...]}: a per-item allow-list; a missing area is "all"
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
);
CREATE UNIQUE INDEX orbit_roles_name ON orbit_roles(orbit_id, name);

ALTER TABLE orbit_members ADD COLUMN custom_role_id TEXT REFERENCES orbit_roles(id) ON DELETE SET NULL;
CREATE INDEX orbit_members_custom_role ON orbit_members(custom_role_id) WHERE custom_role_id IS NOT NULL;
