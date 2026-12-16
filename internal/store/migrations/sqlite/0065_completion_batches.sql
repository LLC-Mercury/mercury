-- Text generators: batch runs. A text generator is an assistant whose config
-- has kind "completion" (the form, prompt and model live in that JSON), so it
-- needs no table of its own; each run is a one-message conversation and shows
-- up in logs and insights like any other. A batch is a CSV of form values run
-- row by row; these tables keep its progress and results on the server, so a
-- visitor can close the page and come back.
CREATE TABLE completion_batches (
    id           TEXT PRIMARY KEY,
    orbit_id     TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    assistant_id TEXT NOT NULL REFERENCES assistants(id) ON DELETE CASCADE,
    end_user     TEXT NOT NULL,                 -- "v:<visitor>", "api:<user>" or "a:<account>"
    source       TEXT NOT NULL,                 -- web | api | console
    file_name    TEXT NOT NULL DEFAULT '',
    status       TEXT NOT NULL,                 -- running | done | stopped | interrupted
    total        INTEGER NOT NULL,
    done         INTEGER NOT NULL DEFAULT 0,    -- rows finished, with or without an error
    failed       INTEGER NOT NULL DEFAULT 0,
    columns_json TEXT NOT NULL DEFAULT '[]',    -- the form variables, in the order of the results
    created_at   INTEGER NOT NULL,
    finished_at  INTEGER
);
CREATE INDEX completion_batches_user ON completion_batches(assistant_id, end_user, created_at);
CREATE INDEX completion_batches_orbit ON completion_batches(orbit_id);

CREATE TABLE completion_batch_rows (
    batch_id    TEXT NOT NULL REFERENCES completion_batches(id) ON DELETE CASCADE,
    idx         INTEGER NOT NULL,               -- 0-based position in the CSV
    inputs_json TEXT NOT NULL,
    status      TEXT NOT NULL DEFAULT 'pending', -- pending | running | done | failed | stopped
    answer      TEXT NOT NULL DEFAULT '',
    error       TEXT NOT NULL DEFAULT '',
    message_id  TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (batch_id, idx)
);
