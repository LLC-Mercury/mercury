-- Password reset links. The link carries a random token; only its SHA-256 is
-- stored. A link works once (used_at), for 30 minutes (expires_at), and a newer
-- request for the same account ends the older ones (they get used_at too).
CREATE TABLE password_resets (
    id         TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    token_hash BLOB NOT NULL UNIQUE,
    expires_at INTEGER NOT NULL,
    used_at    INTEGER,
    created_at INTEGER NOT NULL
);
CREATE INDEX password_resets_account ON password_resets(account_id, created_at);
