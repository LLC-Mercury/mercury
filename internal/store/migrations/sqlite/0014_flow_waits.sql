-- Stage 6: a flow step that waits for a person («Ждать человека»).
--
-- 1. Runs get the status 'waiting' and node runs the status 'waiting'.
--    SQLite cannot change a CHECK constraint, so both tables are rebuilt
--    with the same columns, data and indexes. node_runs is rebuilt too, and
--    dropped first: migrations run with foreign keys on, and dropping
--    flow_runs while node_runs still pointed at it would delete every node
--    run through ON DELETE CASCADE. node_runs_new points at flow_runs_new;
--    renaming flow_runs_new to flow_runs rewrites that reference. Nothing
--    else refers to these tables, and they have no triggers.
CREATE TABLE flow_runs_new (
    id              TEXT PRIMARY KEY,
    flow_id         TEXT NOT NULL REFERENCES flows(id) ON DELETE CASCADE,
    orbit_id        TEXT NOT NULL,
    version_id      TEXT,
    conversation_id TEXT REFERENCES flow_conversations(id) ON DELETE CASCADE,
    source          TEXT NOT NULL,
    account_id      TEXT,
    end_user        TEXT,
    status          TEXT NOT NULL CHECK (status IN ('running', 'waiting', 'succeeded', 'failed', 'stopped', 'paused', 'interrupted')),
    query           TEXT NOT NULL DEFAULT '',
    inputs_json     TEXT NOT NULL DEFAULT '{}',
    outputs_json    TEXT NOT NULL DEFAULT '{}',
    answer          TEXT NOT NULL DEFAULT '',
    error           TEXT NOT NULL DEFAULT '',
    error_node      TEXT NOT NULL DEFAULT '',
    tokens_in       INTEGER NOT NULL DEFAULT 0,
    tokens_out      INTEGER NOT NULL DEFAULT 0,
    cost_micros     INTEGER,
    steps           INTEGER NOT NULL DEFAULT 0,
    elapsed_ms      INTEGER NOT NULL DEFAULT 0,
    created_at      INTEGER NOT NULL,
    finished_at     INTEGER
);

INSERT INTO flow_runs_new (id, flow_id, orbit_id, version_id, conversation_id, source, account_id, end_user, status, query,
    inputs_json, outputs_json, answer, error, error_node, tokens_in, tokens_out, cost_micros, steps, elapsed_ms, created_at, finished_at)
SELECT id, flow_id, orbit_id, version_id, conversation_id, source, account_id, end_user, status, query,
    inputs_json, outputs_json, answer, error, error_node, tokens_in, tokens_out, cost_micros, steps, elapsed_ms, created_at, finished_at
FROM flow_runs;

CREATE TABLE node_runs_new (
    id           TEXT PRIMARY KEY,
    run_id       TEXT NOT NULL REFERENCES flow_runs_new(id) ON DELETE CASCADE,
    node_id      TEXT NOT NULL,
    node_type    TEXT NOT NULL,
    title        TEXT NOT NULL DEFAULT '',
    parent_id    TEXT NOT NULL DEFAULT '',
    iteration    INTEGER,
    status       TEXT NOT NULL CHECK (status IN ('succeeded', 'failed', 'skipped', 'stopped', 'waiting')),
    attempt      INTEGER NOT NULL DEFAULT 1,
    inputs_json  TEXT NOT NULL DEFAULT '{}',
    outputs_json TEXT NOT NULL DEFAULT '{}',
    logs         TEXT NOT NULL DEFAULT '',
    error        TEXT NOT NULL DEFAULT '',
    handle       TEXT NOT NULL DEFAULT '',
    tokens_in    INTEGER NOT NULL DEFAULT 0,
    tokens_out   INTEGER NOT NULL DEFAULT 0,
    seq          INTEGER NOT NULL,
    started_at   INTEGER NOT NULL,
    elapsed_ms   INTEGER NOT NULL DEFAULT 0
);

INSERT INTO node_runs_new (id, run_id, node_id, node_type, title, parent_id, iteration, status, attempt, inputs_json, outputs_json,
    logs, error, handle, tokens_in, tokens_out, seq, started_at, elapsed_ms)
SELECT id, run_id, node_id, node_type, title, parent_id, iteration, status, attempt, inputs_json, outputs_json,
    logs, error, handle, tokens_in, tokens_out, seq, started_at, elapsed_ms
FROM node_runs;

DROP TABLE node_runs;
DROP TABLE flow_runs;
ALTER TABLE flow_runs_new RENAME TO flow_runs;
ALTER TABLE node_runs_new RENAME TO node_runs;

CREATE INDEX flow_runs_flow ON flow_runs(flow_id, created_at DESC);
CREATE INDEX flow_runs_conversation ON flow_runs(conversation_id, created_at) WHERE conversation_id IS NOT NULL;
CREATE INDEX flow_runs_running ON flow_runs(status) WHERE status = 'running';
CREATE INDEX flow_runs_orbit ON flow_runs(orbit_id, created_at);
CREATE INDEX node_runs_run ON node_runs(run_id, seq);

-- 2. What a paused run needs to go on: the outputs of finished steps, the
--    state of every decided edge, the steps ready to start, usage so far
--    (state_json), and for a run of the draft the graph it ran (the draft
--    may change while the run waits; a published version cannot).
CREATE TABLE flow_run_state (
    run_id     TEXT PRIMARY KEY REFERENCES flow_runs(id) ON DELETE CASCADE,
    state_json TEXT NOT NULL,
    graph_json TEXT,
    updated_at INTEGER NOT NULL
);

-- 3. One row per human step that waits. The URL token is shown only in the
--    link (in the run's result and in notifications); its SHA-256 is kept.
--    resumed_at is set when a resumed run took the answer (or the timeout):
--    an answer with resumed_at NULL is still to be fed into its run.
CREATE TABLE flow_waits (
    id           TEXT PRIMARY KEY,
    orbit_id     TEXT NOT NULL,
    flow_id      TEXT NOT NULL REFERENCES flows(id) ON DELETE CASCADE,
    run_id       TEXT NOT NULL REFERENCES flow_runs(id) ON DELETE CASCADE,
    node_id      TEXT NOT NULL,
    token_hash   BLOB NOT NULL UNIQUE,
    title        TEXT NOT NULL DEFAULT '',
    message      TEXT NOT NULL DEFAULT '',
    fields_json  TEXT NOT NULL DEFAULT '[]',
    submit_label TEXT NOT NULL DEFAULT '',
    on_timeout   TEXT NOT NULL DEFAULT 'fail' CHECK (on_timeout IN ('fail', 'branch')),
    status       TEXT NOT NULL CHECK (status IN ('waiting', 'answered', 'expired', 'cancelled')),
    values_json  TEXT NOT NULL DEFAULT '{}',
    responded_by TEXT NOT NULL DEFAULT '',
    notify_error TEXT NOT NULL DEFAULT '',
    created_at   INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL,
    answered_at  INTEGER,
    resumed_at   INTEGER
);
CREATE INDEX flow_waits_flow ON flow_waits(flow_id, created_at DESC);
CREATE INDEX flow_waits_run ON flow_waits(run_id);
-- The timeout loop asks "which waits ran out" and "which answers are not
-- yet in their run" every few seconds.
CREATE INDEX flow_waits_due ON flow_waits(expires_at) WHERE status = 'waiting';
CREATE INDEX flow_waits_unfed ON flow_waits(run_id) WHERE status IN ('answered', 'expired') AND resumed_at IS NULL;
