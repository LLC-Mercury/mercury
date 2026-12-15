-- Stage 6: flow triggers. A trigger starts the published version of a flow
-- on a schedule (cron in a time zone) or when a webhook is called.
--
-- flow_runs.source has no CHECK list, so runs started here simply use the
-- source "trigger" and the end user "trigger:<id>".
CREATE TABLE flow_triggers (
    id            TEXT PRIMARY KEY,
    orbit_id      TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    flow_id       TEXT NOT NULL REFERENCES flows(id) ON DELETE CASCADE,
    kind          TEXT NOT NULL CHECK (kind IN ('schedule', 'webhook')),
    name          TEXT NOT NULL,
    enabled       INTEGER NOT NULL DEFAULT 1,
    -- schedule: 5-field cron or a descriptor (@hourly, @every 1h) and an IANA zone.
    cron_spec     TEXT NOT NULL DEFAULT '',
    timezone      TEXT NOT NULL DEFAULT 'UTC',
    -- Fixed inputs: every scheduled run gets them; a webhook's body overrides them.
    inputs_json   TEXT NOT NULL DEFAULT '{}',
    -- webhook: SHA-256 of the URL token (the token itself is shown once), the
    -- first characters of the token to tell hooks apart, and the optional
    -- signing secret sealed with the orbit's data key.
    token_hash    BLOB UNIQUE,
    token_prefix  TEXT NOT NULL DEFAULT '',
    secret_sealed BLOB,
    next_run_at   INTEGER,
    last_run_at   INTEGER,
    last_run_id   TEXT,
    last_status   TEXT NOT NULL DEFAULT '',
    last_error    TEXT NOT NULL DEFAULT '',
    created_by    TEXT NOT NULL,
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL
);
CREATE INDEX flow_triggers_flow ON flow_triggers(flow_id, created_at);
-- The scheduler asks "which enabled schedules are due" every 15 seconds.
CREATE INDEX flow_triggers_due ON flow_triggers(next_run_at) WHERE kind = 'schedule' AND enabled = 1;
