-- Plugin permissions per orbit: who installs, updates and removes plugins, and
-- who may use plugin debugging. A row exists only for orbits that changed
-- something; the defaults (admins install, debugging off) apply otherwise.
CREATE TABLE plugin_settings (
    orbit_id       TEXT PRIMARY KEY REFERENCES orbits(id) ON DELETE CASCADE,
    install_policy TEXT NOT NULL DEFAULT 'admins' CHECK (install_policy IN ('owners', 'admins', 'editors')),
    debug_policy   TEXT NOT NULL DEFAULT 'off' CHECK (debug_policy IN ('admins', 'off')),
    updated_by     TEXT NOT NULL DEFAULT '',
    updated_at     INTEGER NOT NULL
);
