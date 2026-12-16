-- Stage 6: a flow step that waits for a person («Ждать человека»).
--
-- 1. Runs and node runs get the status 'waiting'. PostgreSQL changes the
--    CHECKs in place; SQLite had to rebuild both tables (migrations/sqlite/0014).
ALTER TABLE flow_runs DROP CONSTRAINT flow_runs_status_check;
ALTER TABLE flow_runs ADD CONSTRAINT flow_runs_status_check
    CHECK (status IN ('running', 'waiting', 'succeeded', 'failed', 'stopped', 'paused', 'interrupted'));
ALTER TABLE node_runs DROP CONSTRAINT node_runs_status_check;
ALTER TABLE node_runs ADD CONSTRAINT node_runs_status_check
    CHECK (status IN ('succeeded', 'failed', 'skipped', 'stopped', 'waiting'));

-- 2. What a paused run needs to go on: the outputs of finished steps, the
--    state of every decided edge, the steps ready to start, usage so far
--    (state_json), and for a run of the draft the graph it ran (the draft
--    may change while the run waits; a published version cannot).
CREATE TABLE flow_run_state (
    run_id     TEXT PRIMARY KEY REFERENCES flow_runs(id) ON DELETE CASCADE,
    state_json TEXT NOT NULL,
    graph_json TEXT,
    updated_at BIGINT NOT NULL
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
    token_hash   BYTEA NOT NULL UNIQUE,
    title        TEXT NOT NULL DEFAULT '',
    message      TEXT NOT NULL DEFAULT '',
    fields_json  TEXT NOT NULL DEFAULT '[]',
    submit_label TEXT NOT NULL DEFAULT '',
    on_timeout   TEXT NOT NULL DEFAULT 'fail' CHECK (on_timeout IN ('fail', 'branch')),
    status       TEXT NOT NULL CHECK (status IN ('waiting', 'answered', 'expired', 'cancelled')),
    values_json  TEXT NOT NULL DEFAULT '{}',
    responded_by TEXT NOT NULL DEFAULT '',
    notify_error TEXT NOT NULL DEFAULT '',
    created_at   BIGINT NOT NULL,
    expires_at   BIGINT NOT NULL,
    answered_at  BIGINT,
    resumed_at   BIGINT
);
CREATE INDEX flow_waits_flow ON flow_waits(flow_id, created_at DESC);
CREATE INDEX flow_waits_run ON flow_waits(run_id);
-- The timeout loop asks "which waits ran out" and "which answers are not
-- yet in their run" every few seconds.
CREATE INDEX flow_waits_due ON flow_waits(expires_at) WHERE status = 'waiting';
CREATE INDEX flow_waits_unfed ON flow_waits(run_id) WHERE status IN ('answered', 'expired') AND resumed_at IS NULL;
