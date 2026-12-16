-- Archived logs. Per orbit: how long conversations, messages, flow runs and
-- node runs (traces) stay in the database (live_days, 0 = forever, the old
-- behaviour) and how long the archive files are kept (archive_days, 0 = never
-- delete). A daily job writes records older than live_days to one gzip JSONL
-- file per orbit per day in blob storage, lists it here and deletes the rows.
CREATE TABLE orbit_log_archive (
    orbit_id      TEXT PRIMARY KEY REFERENCES orbits(id) ON DELETE CASCADE,
    live_days     INTEGER NOT NULL DEFAULT 0 CHECK (live_days >= 0),
    archive_days  INTEGER NOT NULL DEFAULT 0 CHECK (archive_days >= 0),
    last_run_at   INTEGER NOT NULL DEFAULT 0,
    last_status   TEXT NOT NULL DEFAULT '',
    last_error    TEXT NOT NULL DEFAULT '',
    last_archives INTEGER NOT NULL DEFAULT 0,
    last_records  INTEGER NOT NULL DEFAULT 0,
    updated_by    TEXT NOT NULL DEFAULT '',
    updated_at    INTEGER NOT NULL
);

-- One row per archive file. day is the UTC day the records were created
-- (YYYY-MM-DD); part is 2, 3, ... only when records of an already archived day
-- turn up later (a run that finished after its day was archived). state is
-- 'pending' until every archived row is deleted from the live tables, then
-- 'complete'; a crash in between is finished by the next run.
CREATE TABLE log_archives (
    id            TEXT PRIMARY KEY,
    orbit_id      TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    day           TEXT NOT NULL,
    part          INTEGER NOT NULL DEFAULT 1,
    blob_key      TEXT NOT NULL,
    size          INTEGER NOT NULL DEFAULT 0,
    sha256        TEXT NOT NULL DEFAULT '',
    conversations INTEGER NOT NULL DEFAULT 0,
    messages      INTEGER NOT NULL DEFAULT 0,
    flow_runs     INTEGER NOT NULL DEFAULT 0,
    node_runs     INTEGER NOT NULL DEFAULT 0,
    tokens_in     INTEGER NOT NULL DEFAULT 0,
    tokens_out    INTEGER NOT NULL DEFAULT 0,
    cost_micros   INTEGER NOT NULL DEFAULT 0,
    state         TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'complete')),
    created_at    INTEGER NOT NULL,
    UNIQUE (orbit_id, day, part)
);

-- A lease per orbit, so two replicas never archive the same orbit at once.
CREATE TABLE log_archive_leases (
    orbit_id   TEXT PRIMARY KEY REFERENCES orbits(id) ON DELETE CASCADE,
    holder     TEXT NOT NULL,
    expires_at INTEGER NOT NULL
);
