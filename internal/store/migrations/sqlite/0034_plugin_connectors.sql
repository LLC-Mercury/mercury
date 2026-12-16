-- Connectors of the kind 'plugin' (a WASM plugin that gives tools). SQLite
-- cannot change a CHECK constraint, so the table is rebuilt with the same
-- columns, data and index (as in 0029). connector_oauth_flows refers to
-- connectors by name, so it follows the new table; sign-ins in progress at the
-- moment of the upgrade are dropped by the cascade and simply start again.
CREATE TABLE connectors_new (
    id          TEXT PRIMARY KEY,
    orbit_id    TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL CHECK (kind IN ('openapi', 'mcp', 'mcp-stdio', 'web_search', 'flow', 'plugin')),
    name        TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    config_json TEXT NOT NULL DEFAULT '{}',
    -- the OpenAPI document; for a plugin, its manifest (JSON)
    spec        TEXT NOT NULL DEFAULT '',
    -- the secret (token, key, password; for OAuth the sealed token set; for
    -- mcp-stdio the sealed environment; for a plugin the sealed settings)
    enc_auth    BLOB,
    auth_hint   TEXT NOT NULL DEFAULT '',
    tools_json  TEXT NOT NULL DEFAULT '[]',
    off_json    TEXT NOT NULL DEFAULT '[]',
    checked_at  INTEGER NOT NULL DEFAULT 0,
    error       TEXT NOT NULL DEFAULT '',
    created_by  TEXT NOT NULL,
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
);

INSERT INTO connectors_new (id, orbit_id, kind, name, description, config_json, spec, enc_auth, auth_hint,
    tools_json, off_json, checked_at, error, created_by, created_at, updated_at)
SELECT id, orbit_id, kind, name, description, config_json, spec, enc_auth, auth_hint,
    tools_json, off_json, checked_at, error, created_by, created_at, updated_at
FROM connectors;

DROP TABLE connectors;
ALTER TABLE connectors_new RENAME TO connectors;
CREATE INDEX connectors_orbit ON connectors(orbit_id);

-- Which orbit uploaded which plugin module: an orbit may only connect a module
-- it uploaded itself (files are shared by hash, uploads are not).
CREATE TABLE plugin_uploads (
    orbit_id    TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    sha256      TEXT NOT NULL,
    size        INTEGER NOT NULL,
    manifest    TEXT NOT NULL DEFAULT '',
    uploaded_by TEXT NOT NULL,
    created_at  INTEGER NOT NULL,
    PRIMARY KEY (orbit_id, sha256)
);
CREATE INDEX plugin_uploads_created ON plugin_uploads(created_at);
