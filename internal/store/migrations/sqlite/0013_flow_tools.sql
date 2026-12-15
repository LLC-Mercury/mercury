-- A published flow can be a tool: connectors get the kind 'flow' (config_json
-- holds flow_id). SQLite cannot change a CHECK constraint, so the table is
-- rebuilt with the same columns, data and index. No other table refers to
-- connectors, and it has no triggers.
CREATE TABLE connectors_new (
    id          TEXT PRIMARY KEY,
    orbit_id    TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL CHECK (kind IN ('openapi', 'mcp', 'web_search', 'flow')),
    name        TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    -- non-secret settings: server address, auth scheme, header name, search service, flow
    config_json TEXT NOT NULL DEFAULT '{}',
    -- the OpenAPI document as imported
    spec        TEXT NOT NULL DEFAULT '',
    -- the secret (token, key, password), sealed with the orbit data key
    enc_auth    BLOB,
    auth_hint   TEXT NOT NULL DEFAULT '',
    -- tools found at the last check, and those turned off by people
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
