-- Connectors of the kind 'mcp-stdio' (a local MCP server run as a process) and
-- sign-in through OAuth for remote MCP servers. SQLite cannot change a CHECK
-- constraint, so the table is rebuilt with the same columns, data and index
-- (as in 0013). No other table refers to connectors and it has no triggers.
CREATE TABLE connectors_new (
    id          TEXT PRIMARY KEY,
    orbit_id    TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL CHECK (kind IN ('openapi', 'mcp', 'mcp-stdio', 'web_search', 'flow')),
    name        TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    config_json TEXT NOT NULL DEFAULT '{}',
    spec        TEXT NOT NULL DEFAULT '',
    -- the secret (token, key, password; for OAuth the sealed token set; for
    -- mcp-stdio the sealed environment), sealed with the orbit data key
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

-- A sign-in in progress: started by an admin for one connector, finished by
-- the callback within minutes. enc_data (verifier, endpoints, client) is
-- sealed with the orbit data key.
CREATE TABLE connector_oauth_flows (
    state        TEXT PRIMARY KEY,
    orbit_id     TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    connector_id TEXT NOT NULL REFERENCES connectors(id) ON DELETE CASCADE,
    account_id   TEXT NOT NULL,
    enc_data     BLOB NOT NULL,
    expires_at   INTEGER NOT NULL
);
CREATE INDEX connector_oauth_flows_expires ON connector_oauth_flows(expires_at);
