-- Stage 4: flows (graphs of nodes), their published versions and runs.

-- The draft graph lives in the flow row. revision grows with every save, so a
-- save based on an older revision is refused instead of overwriting someone.
CREATE TABLE flows (
    id              TEXT PRIMARY KEY,
    orbit_id        TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    kind            TEXT NOT NULL CHECK (kind IN ('flow', 'chat')),
    name            TEXT NOT NULL,
    description     TEXT NOT NULL DEFAULT '',
    graph_json      TEXT NOT NULL,
    revision        INTEGER NOT NULL DEFAULT 1,
    live_version_id TEXT,
    created_by      TEXT NOT NULL,
    created_at      INTEGER NOT NULL,
    updated_by      TEXT NOT NULL,
    updated_at      INTEGER NOT NULL
);
CREATE INDEX flows_orbit ON flows(orbit_id, updated_at DESC);

CREATE TABLE flow_versions (
    id           TEXT PRIMARY KEY,
    flow_id      TEXT NOT NULL REFERENCES flows(id) ON DELETE CASCADE,
    number       INTEGER NOT NULL,
    graph_json   TEXT NOT NULL,
    notes        TEXT NOT NULL DEFAULT '',
    published_by TEXT NOT NULL,
    published_at INTEGER NOT NULL,
    UNIQUE (flow_id, number)
);

-- Conversations of chat flows. Like assistant conversations, they belong to a
-- console account or to an end user.
CREATE TABLE flow_conversations (
    id         TEXT PRIMARY KEY,
    flow_id    TEXT NOT NULL REFERENCES flows(id) ON DELETE CASCADE,
    account_id TEXT REFERENCES accounts(id) ON DELETE SET NULL,
    end_user   TEXT,
    source     TEXT NOT NULL DEFAULT 'console',
    title      TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX flow_conversations_owner ON flow_conversations(flow_id, account_id, updated_at DESC);

-- version_id is NULL for a run of the draft. source: console, api, web.
CREATE TABLE flow_runs (
    id              TEXT PRIMARY KEY,
    flow_id         TEXT NOT NULL REFERENCES flows(id) ON DELETE CASCADE,
    orbit_id        TEXT NOT NULL,
    version_id      TEXT,
    conversation_id TEXT REFERENCES flow_conversations(id) ON DELETE CASCADE,
    source          TEXT NOT NULL,
    account_id      TEXT,
    end_user        TEXT,
    status          TEXT NOT NULL CHECK (status IN ('running', 'succeeded', 'failed', 'stopped', 'paused', 'interrupted')),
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
CREATE INDEX flow_runs_flow ON flow_runs(flow_id, created_at DESC);
CREATE INDEX flow_runs_conversation ON flow_runs(conversation_id, created_at) WHERE conversation_id IS NOT NULL;
CREATE INDEX flow_runs_running ON flow_runs(status) WHERE status = 'running';

-- One row per node execution; a loop gives one row per item for each inner node.
CREATE TABLE node_runs (
    id           TEXT PRIMARY KEY,
    run_id       TEXT NOT NULL REFERENCES flow_runs(id) ON DELETE CASCADE,
    node_id      TEXT NOT NULL,
    node_type    TEXT NOT NULL,
    title        TEXT NOT NULL DEFAULT '',
    parent_id    TEXT NOT NULL DEFAULT '',
    iteration    INTEGER,
    status       TEXT NOT NULL CHECK (status IN ('succeeded', 'failed', 'skipped', 'stopped')),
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
CREATE INDEX node_runs_run ON node_runs(run_id, seq);
