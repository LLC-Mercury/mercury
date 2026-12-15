-- Orbit invitations. The link carries a random token; only its SHA-256 is stored.
-- An invite is bound to an email: only the account with that email can accept it.

CREATE TABLE orbit_invites (
    id          TEXT PRIMARY KEY,
    orbit_id    TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    email       TEXT NOT NULL COLLATE NOCASE,
    role        TEXT NOT NULL CHECK (role IN ('admin', 'editor', 'viewer')),
    token_hash  BLOB NOT NULL UNIQUE,
    invited_by  TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    expires_at  INTEGER NOT NULL,
    accepted_at INTEGER,
    revoked_at  INTEGER,
    created_at  INTEGER NOT NULL
);
CREATE INDEX orbit_invites_orbit ON orbit_invites(orbit_id, created_at);
