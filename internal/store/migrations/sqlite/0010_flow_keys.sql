-- Service API keys of flows. Like api_keys (assistants): only a SHA-256 hash
-- is stored, prefix tells keys apart in lists. Flow keys start with "mf-".
CREATE TABLE flow_api_keys (
    id           TEXT PRIMARY KEY,
    orbit_id     TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    flow_id      TEXT NOT NULL REFERENCES flows(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    prefix       TEXT NOT NULL,
    key_hash     BLOB NOT NULL UNIQUE,
    created_by   TEXT NOT NULL,
    created_at   INTEGER NOT NULL,
    last_used_at INTEGER
);
CREATE INDEX flow_api_keys_flow ON flow_api_keys(flow_id, created_at);
