-- Stage 1: model provider keys, assistants and their conversations.

-- A provider account an orbit connected (a Gemini key, an Ollama URL...).
-- The key is encrypted with the orbit's data key; key_hint keeps the last
-- characters so people can tell keys apart without seeing them.
CREATE TABLE provider_credentials (
    id         TEXT PRIMARY KEY,
    orbit_id   TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL,
    name       TEXT NOT NULL,
    base_url   TEXT NOT NULL DEFAULT '',
    enc_key    BLOB,
    key_hint   TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    UNIQUE (orbit_id, name)
);

CREATE TABLE assistants (
    id          TEXT PRIMARY KEY,
    orbit_id    TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    config_json TEXT NOT NULL,
    created_by  TEXT NOT NULL,
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
);
CREATE INDEX assistants_orbit ON assistants(orbit_id, updated_at DESC);

CREATE TABLE conversations (
    id           TEXT PRIMARY KEY,
    assistant_id TEXT NOT NULL REFERENCES assistants(id) ON DELETE CASCADE,
    account_id   TEXT REFERENCES accounts(id) ON DELETE SET NULL,
    title        TEXT NOT NULL DEFAULT '',
    inputs_json  TEXT NOT NULL DEFAULT '{}',
    created_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL
);
CREATE INDEX conversations_assistant ON conversations(assistant_id, account_id, updated_at DESC);

-- One row per question and answer. Usage comes from the provider's own report.
CREATE TABLE messages (
    id              TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    query           TEXT NOT NULL,
    answer          TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL CHECK (status IN ('done', 'stopped', 'error')),
    error           TEXT NOT NULL DEFAULT '',
    model           TEXT NOT NULL DEFAULT '',
    tokens_in       INTEGER NOT NULL DEFAULT 0,
    tokens_out      INTEGER NOT NULL DEFAULT 0,
    latency_ms      INTEGER NOT NULL DEFAULT 0,
    created_at      INTEGER NOT NULL
);
CREATE INDEX messages_conversation ON messages(conversation_id, created_at);
