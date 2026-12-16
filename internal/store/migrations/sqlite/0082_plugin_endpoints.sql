-- Plugin endpoints: an admin enables an endpoint a plugin declares; Mercury
-- issues an unguessable address /x/{token}. The token is kept as a hash (the
-- lookup) and sealed with the orbit key (so admins can copy the address again).
CREATE TABLE plugin_endpoints (
    id           TEXT PRIMARY KEY,
    orbit_id     TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    connector_id TEXT NOT NULL REFERENCES connectors(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    enabled      INTEGER NOT NULL DEFAULT 1,
    token_hash   BLOB NOT NULL UNIQUE,
    token_enc    BLOB NOT NULL,
    created_by   TEXT NOT NULL,
    created_at   INTEGER NOT NULL,
    rotated_at   INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX plugin_endpoints_name ON plugin_endpoints(connector_id, name);
CREATE INDEX plugin_endpoints_orbit ON plugin_endpoints(orbit_id);

CREATE TABLE plugin_endpoint_calls (
    id          TEXT PRIMARY KEY,
    endpoint_id TEXT NOT NULL REFERENCES plugin_endpoints(id) ON DELETE CASCADE,
    orbit_id    TEXT NOT NULL,
    method      TEXT NOT NULL,
    status      INTEGER NOT NULL,
    duration_ms INTEGER NOT NULL,
    error       TEXT NOT NULL DEFAULT '',
    size        INTEGER NOT NULL DEFAULT 0,
    created_at  INTEGER NOT NULL
);
CREATE INDEX plugin_endpoint_calls_endpoint ON plugin_endpoint_calls(endpoint_id, created_at);
