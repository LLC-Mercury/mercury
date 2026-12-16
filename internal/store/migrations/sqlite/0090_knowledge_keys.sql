-- Knowledge API keys (mkb-...): orbit-level keys for the knowledge Service API.
-- Only a SHA-256 hash is stored; prefix identifies the key in lists. A key sees
-- every base of the orbit (all_bases = 1) or only those in knowledge_key_bases.
-- access is 'read' (search, list) or 'write' (also documents). calls counts
-- accepted requests.
CREATE TABLE knowledge_keys (
    id           TEXT PRIMARY KEY,
    orbit_id     TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    prefix       TEXT NOT NULL,
    key_hash     BLOB NOT NULL UNIQUE,
    access       TEXT NOT NULL CHECK (access IN ('read', 'write')),
    all_bases    INTEGER NOT NULL DEFAULT 1 CHECK (all_bases IN (0, 1)),
    expires_at   INTEGER,
    calls        INTEGER NOT NULL DEFAULT 0,
    created_by   TEXT NOT NULL,
    created_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL,
    last_used_at INTEGER
);
CREATE INDEX knowledge_keys_orbit ON knowledge_keys(orbit_id, created_at);

CREATE TABLE knowledge_key_bases (
    key_id     TEXT NOT NULL REFERENCES knowledge_keys(id) ON DELETE CASCADE,
    library_id TEXT NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    PRIMARY KEY (key_id, library_id)
);
CREATE INDEX knowledge_key_bases_library ON knowledge_key_bases(library_id);
