-- Mercury core schema. Times are Unix milliseconds (INTEGER). IDs are UUIDv7 text.

CREATE TABLE accounts (
    id            TEXT PRIMARY KEY,
    email         TEXT NOT NULL UNIQUE COLLATE NOCASE,
    password_hash TEXT NOT NULL,
    name          TEXT NOT NULL,
    locale        TEXT NOT NULL DEFAULT 'ru',
    status        TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    created_at    INTEGER NOT NULL
);

CREATE TABLE orbits (
    id         TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    plan       TEXT NOT NULL DEFAULT 'free',
    created_at INTEGER NOT NULL
);

CREATE TABLE orbit_members (
    orbit_id   TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    role       TEXT NOT NULL CHECK (role IN ('owner', 'admin', 'editor', 'viewer')),
    joined_at  INTEGER NOT NULL,
    PRIMARY KEY (orbit_id, account_id)
);
CREATE INDEX orbit_members_account ON orbit_members(account_id);

-- Envelope encryption: one data key per orbit, wrapped by the master key.
CREATE TABLE secrets_keys (
    orbit_id    TEXT PRIMARY KEY REFERENCES orbits(id) ON DELETE CASCADE,
    wrapped_dek BLOB NOT NULL,
    created_at  INTEGER NOT NULL
);

-- Refresh tokens rotate on every use; reuse of a spent token revokes the whole family.
CREATE TABLE refresh_tokens (
    id         TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    family_id  TEXT NOT NULL,
    token_hash BLOB NOT NULL UNIQUE,
    expires_at INTEGER NOT NULL,
    used_at    INTEGER,
    revoked_at INTEGER,
    user_agent TEXT,
    ip         TEXT,
    created_at INTEGER NOT NULL
);
CREATE INDEX refresh_tokens_family ON refresh_tokens(family_id);
CREATE INDEX refresh_tokens_expires ON refresh_tokens(expires_at);

-- Built-in job queue (replaces Celery + Redis).
CREATE TABLE jobs (
    id           TEXT PRIMARY KEY,
    kind         TEXT NOT NULL,
    payload_json TEXT NOT NULL DEFAULT '{}',
    status       TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed')),
    priority     INTEGER NOT NULL DEFAULT 0,
    run_at       INTEGER NOT NULL,
    lease_until  INTEGER,
    attempts     INTEGER NOT NULL DEFAULT 0,
    max_attempts INTEGER NOT NULL DEFAULT 5,
    last_error   TEXT,
    dedupe_key   TEXT UNIQUE,
    created_at   INTEGER NOT NULL,
    finished_at  INTEGER
);
CREATE INDEX jobs_ready ON jobs(status, priority DESC, run_at);

-- Cron: one row per schedule; replicas claim a tick with a compare-and-set on next_run.
CREATE TABLE cron_state (
    name     TEXT PRIMARY KEY,
    next_run INTEGER NOT NULL,
    last_run INTEGER
);

CREATE TABLE audit_log (
    id         TEXT PRIMARY KEY,
    orbit_id   TEXT,
    actor_id   TEXT,
    action     TEXT NOT NULL,
    target     TEXT,
    meta_json  TEXT,
    created_at INTEGER NOT NULL
);
CREATE INDEX audit_log_orbit ON audit_log(orbit_id, created_at);
