-- File security scan: per-orbit settings and a short log of blocked uploads.
-- Settings rows exist only for orbits that changed something; the defaults
-- apply otherwise (macros allowed, antivirus on when the operator set one up,
-- an unreachable antivirus lets files through).
CREATE TABLE file_scan_settings (
    orbit_id     TEXT PRIMARY KEY REFERENCES orbits(id) ON DELETE CASCADE,
    block_macros INTEGER NOT NULL DEFAULT 0,
    clamav       INTEGER NOT NULL DEFAULT 1,
    fail_mode    TEXT NOT NULL DEFAULT 'open' CHECK (fail_mode IN ('open', 'closed')),
    updated_at   INTEGER NOT NULL
);

-- Blocked files only; old rows are pruned when new ones arrive (see filescan).
CREATE TABLE file_scan_events (
    id         TEXT PRIMARY KEY,
    orbit_id   TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    actor_id   TEXT NOT NULL DEFAULT '',
    file_name  TEXT NOT NULL,
    size       INTEGER NOT NULL DEFAULT 0,
    rule       TEXT NOT NULL,
    reason     TEXT NOT NULL,
    source     TEXT NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX file_scan_events_orbit ON file_scan_events(orbit_id, created_at);
