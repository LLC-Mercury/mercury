-- Publishing: frozen versions, a public chat link and Service API keys.

-- A published version is a frozen copy of the assistant's settings. The draft
-- can change freely; people outside the console always talk to the live version.
CREATE TABLE assistant_versions (
    id           TEXT PRIMARY KEY,
    assistant_id TEXT NOT NULL REFERENCES assistants(id) ON DELETE CASCADE,
    number       INTEGER NOT NULL,
    name         TEXT NOT NULL,
    config_json  TEXT NOT NULL,
    notes        TEXT NOT NULL DEFAULT '',
    published_by TEXT NOT NULL,
    published_at INTEGER NOT NULL,
    UNIQUE (assistant_id, number)
);

ALTER TABLE assistants ADD COLUMN live_version_id TEXT REFERENCES assistant_versions(id) ON DELETE SET NULL;
ALTER TABLE assistants ADD COLUMN public_code TEXT;
ALTER TABLE assistants ADD COLUMN public_enabled INTEGER NOT NULL DEFAULT 0;
CREATE UNIQUE INDEX assistants_public_code ON assistants(public_code) WHERE public_code IS NOT NULL;

-- Conversations now belong either to a console account or to an end user:
-- "v:<visitor>" for the public link, "api:<user>" for the Service API.
ALTER TABLE conversations ADD COLUMN end_user TEXT;
ALTER TABLE conversations ADD COLUMN source TEXT NOT NULL DEFAULT 'console';
CREATE INDEX conversations_end_user ON conversations(assistant_id, end_user, updated_at DESC) WHERE end_user IS NOT NULL;

-- Service API keys: only a SHA-256 hash is stored; prefix identifies the key in lists.
CREATE TABLE api_keys (
    id           TEXT PRIMARY KEY,
    orbit_id     TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    assistant_id TEXT NOT NULL REFERENCES assistants(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    prefix       TEXT NOT NULL,
    key_hash     BLOB NOT NULL UNIQUE,
    created_by   TEXT NOT NULL,
    created_at   INTEGER NOT NULL,
    last_used_at INTEGER
);
CREATE INDEX api_keys_assistant ON api_keys(assistant_id, created_at);
