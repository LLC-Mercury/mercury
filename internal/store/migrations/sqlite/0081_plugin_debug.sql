-- Plugin debugging: orbit-scoped debug keys (stored as a hash, shown once, at
-- most 7 days) and the recent calls of debug plugins. A debug plugin itself is
-- a connector of the kind 'plugin' whose config names its key; it is deleted
-- with the key (see connector/debug.go).
CREATE TABLE plugin_debug_keys (
    id          TEXT PRIMARY KEY,
    orbit_id    TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    key_hash    BLOB NOT NULL UNIQUE,
    key_hint    TEXT NOT NULL DEFAULT '',
    created_by  TEXT NOT NULL,
    created_at  INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL,
    revoked_at  INTEGER NOT NULL DEFAULT 0,
    last_used_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX plugin_debug_keys_orbit ON plugin_debug_keys(orbit_id);

CREATE TABLE plugin_debug_calls (
    id           TEXT PRIMARY KEY,
    orbit_id     TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    connector_id TEXT NOT NULL,
    tool         TEXT NOT NULL,
    input        TEXT NOT NULL DEFAULT '',
    output       TEXT NOT NULL DEFAULT '',
    error        TEXT NOT NULL DEFAULT '',
    logs         TEXT NOT NULL DEFAULT '',
    is_error     INTEGER NOT NULL DEFAULT 0,
    duration_ms  INTEGER NOT NULL DEFAULT 0,
    created_at   INTEGER NOT NULL
);
CREATE INDEX plugin_debug_calls_connector ON plugin_debug_calls(connector_id, created_at);
