-- Connectors of the kind 'mcp-stdio' (a local MCP server run as a process) and
-- sign-in through OAuth for remote MCP servers. The CHECK is changed in place
-- (SQLite rebuilt the table).
ALTER TABLE connectors DROP CONSTRAINT connectors_kind_check;
ALTER TABLE connectors ADD CONSTRAINT connectors_kind_check
    CHECK (kind IN ('openapi', 'mcp', 'mcp-stdio', 'web_search', 'flow'));

-- A sign-in in progress: started by an admin for one connector, finished by
-- the callback within minutes. enc_data (verifier, endpoints, client) is
-- sealed with the orbit data key.
CREATE TABLE connector_oauth_flows (
    state        TEXT PRIMARY KEY,
    orbit_id     TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    connector_id TEXT NOT NULL REFERENCES connectors(id) ON DELETE CASCADE,
    account_id   TEXT NOT NULL,
    enc_data     BYTEA NOT NULL,
    expires_at   BIGINT NOT NULL
);
CREATE INDEX connector_oauth_flows_expires ON connector_oauth_flows(expires_at);
