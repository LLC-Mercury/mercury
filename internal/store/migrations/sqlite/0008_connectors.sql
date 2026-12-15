-- Connectors give agents tools: an API described by OpenAPI, an MCP server
-- or a web search service. Built-in tools (time, calculator, reading a page)
-- need no row.
CREATE TABLE connectors (
    id          TEXT PRIMARY KEY,
    orbit_id    TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL CHECK (kind IN ('openapi', 'mcp', 'web_search')),
    name        TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    -- non-secret settings: server address, auth scheme, header name, search service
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
CREATE INDEX connectors_orbit ON connectors(orbit_id);

-- What an agent did before answering: tool calls with their results.
ALTER TABLE messages ADD COLUMN steps_json TEXT NOT NULL DEFAULT '[]';
