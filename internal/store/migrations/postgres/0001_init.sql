-- Mercury core schema for PostgreSQL 16 or newer. Times are Unix milliseconds
-- (BIGINT). IDs are UUIDv7 text. This set has the same versions, tables and
-- columns as migrations/sqlite (a test compares them); SQLite's INTEGER is
-- BIGINT, REAL is DOUBLE PRECISION, BLOB is BYTEA, and a NOCASE text column
-- is CITEXT. Flags stay 0/1 integers, JSON documents stay TEXT.

CREATE EXTENSION IF NOT EXISTS citext;

-- Helpers behind the SQLite functions that Mercury's queries use. store.Rebind
-- renames json_extract, json_each, json_tree, json_type and json_valid to these.

-- Text to jsonb, or NULL when the text is not JSON (SQLite's json_valid).
CREATE FUNCTION mercury_json(t text) RETURNS jsonb LANGUAGE sql IMMUTABLE PARALLEL SAFE AS
$$ SELECT CASE WHEN pg_input_is_valid(t, 'jsonb') THEN t::jsonb END $$;

CREATE FUNCTION mercury_json_valid(t text) RETURNS boolean LANGUAGE sql IMMUTABLE PARALLEL SAFE AS
$$ SELECT pg_input_is_valid(t, 'jsonb') $$;

-- json_extract(doc, '$.a.b'): the value as text, NULL when absent or null.
-- Only dotted object paths are supported.
CREATE FUNCTION mercury_json_extract(j jsonb, path text) RETURNS text LANGUAGE sql IMMUTABLE PARALLEL SAFE AS
$$ SELECT j #>> string_to_array(regexp_replace(path, '^\$\.?', ''), '.') $$;

CREATE FUNCTION mercury_json_extract(t text, path text) RETURNS text LANGUAGE sql IMMUTABLE PARALLEL SAFE AS
$$ SELECT mercury_json(t) #>> string_to_array(regexp_replace(path, '^\$\.?', ''), '.') $$;

-- json_each(array): one row per element, as text.
CREATE FUNCTION mercury_json_each(t text) RETURNS TABLE (key text, value text) LANGUAGE sql IMMUTABLE PARALLEL SAFE AS
$$ SELECT (e.n - 1)::text, e.v FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(mercury_json(t)) = 'array' THEN mercury_json(t) END) WITH ORDINALITY AS e(v, n) $$;

-- json_tree(doc): every node of the document: its value (jsonb) and its type
-- named as SQLite names it (object, array, text, integer/real -> real, true,
-- false, null).
CREATE FUNCTION mercury_json_type_name(j jsonb) RETURNS text LANGUAGE sql IMMUTABLE PARALLEL SAFE AS
$$ SELECT CASE jsonb_typeof(j) WHEN 'string' THEN 'text' WHEN 'number' THEN 'real'
       WHEN 'boolean' THEN (j #>> '{}') ELSE jsonb_typeof(j) END $$;

CREATE FUNCTION mercury_json_tree(t text) RETURNS TABLE (value jsonb, type text) LANGUAGE sql IMMUTABLE PARALLEL SAFE AS
$$ SELECT x, mercury_json_type_name(x) FROM jsonb_path_query(mercury_json(t), 'strict $.**') AS x $$;

-- json_type(doc, '$.a.b'): the type of the value at the path, NULL when absent.
CREATE FUNCTION mercury_json_type(j jsonb, path text) RETURNS text LANGUAGE sql IMMUTABLE PARALLEL SAFE AS
$$ SELECT mercury_json_type_name(j #> string_to_array(regexp_replace(path, '^\$\.?', ''), '.')) $$;

CREATE FUNCTION mercury_json_type(t text, path text) RETURNS text LANGUAGE sql IMMUTABLE PARALLEL SAFE AS
$$ SELECT mercury_json_type(mercury_json(t), path) $$;

-- Case folding of text compared by metadata filters (lower() folds Cyrillic
-- only in a UTF-8 database, which Mercury requires).
CREATE FUNCTION mercury_fold(t text) RETURNS text LANGUAGE sql IMMUTABLE PARALLEL SAFE AS
$$ SELECT lower(t) $$;

CREATE TABLE accounts (
    id            TEXT PRIMARY KEY,
    email         CITEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    name          TEXT NOT NULL,
    locale        TEXT NOT NULL DEFAULT 'ru',
    status        TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    created_at    BIGINT NOT NULL
);

CREATE TABLE orbits (
    id         TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    plan       TEXT NOT NULL DEFAULT 'free',
    created_at BIGINT NOT NULL
);

CREATE TABLE orbit_members (
    orbit_id   TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    role       TEXT NOT NULL CHECK (role IN ('owner', 'admin', 'editor', 'viewer')),
    joined_at  BIGINT NOT NULL,
    PRIMARY KEY (orbit_id, account_id)
);
CREATE INDEX orbit_members_account ON orbit_members(account_id);

-- Envelope encryption: one data key per orbit, wrapped by the master key.
CREATE TABLE secrets_keys (
    orbit_id    TEXT PRIMARY KEY REFERENCES orbits(id) ON DELETE CASCADE,
    wrapped_dek BYTEA NOT NULL,
    created_at  BIGINT NOT NULL
);

-- Refresh tokens rotate on every use; reuse of a spent token revokes the whole family.
CREATE TABLE refresh_tokens (
    id         TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    family_id  TEXT NOT NULL,
    token_hash BYTEA NOT NULL UNIQUE,
    expires_at BIGINT NOT NULL,
    used_at    BIGINT,
    revoked_at BIGINT,
    user_agent TEXT,
    ip         TEXT,
    created_at BIGINT NOT NULL
);
CREATE INDEX refresh_tokens_family ON refresh_tokens(family_id);
CREATE INDEX refresh_tokens_expires ON refresh_tokens(expires_at);

-- Built-in job queue (replaces Celery + Redis).
CREATE TABLE jobs (
    id           TEXT PRIMARY KEY,
    kind         TEXT NOT NULL,
    payload_json TEXT NOT NULL DEFAULT '{}',
    status       TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed')),
    priority     BIGINT NOT NULL DEFAULT 0,
    run_at       BIGINT NOT NULL,
    lease_until  BIGINT,
    attempts     BIGINT NOT NULL DEFAULT 0,
    max_attempts BIGINT NOT NULL DEFAULT 5,
    last_error   TEXT,
    dedupe_key   TEXT UNIQUE,
    created_at   BIGINT NOT NULL,
    finished_at  BIGINT
);
CREATE INDEX jobs_ready ON jobs(status, priority DESC, run_at);

-- Cron: one row per schedule; replicas claim a tick with a compare-and-set on next_run.
CREATE TABLE cron_state (
    name     TEXT PRIMARY KEY,
    next_run BIGINT NOT NULL,
    last_run BIGINT
);

CREATE TABLE audit_log (
    id         TEXT PRIMARY KEY,
    orbit_id   TEXT,
    actor_id   TEXT,
    action     TEXT NOT NULL,
    target     TEXT,
    meta_json  TEXT,
    created_at BIGINT NOT NULL
);
CREATE INDEX audit_log_orbit ON audit_log(orbit_id, created_at);
