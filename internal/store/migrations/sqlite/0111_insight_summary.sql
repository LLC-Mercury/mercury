-- Daily numbers of archived logs. The log archive job moves old messages and
-- flow runs into files; before it deletes them it writes, per archive file,
-- app and source, what Insights needs to keep its charts continuous: answers
-- and runs, people, errors, time, tokens, cost, ratings, moderated and ready
-- answers. Insights adds these rows to the live rows (the archived rows are
-- gone from the live tables, so nothing is counted twice).
--
-- archive_id is the file the rows came from; it has no foreign key because an
-- archive file may expire or be deleted while its numbers (which name no one)
-- stay. app_id is an assistant or a flow, so a delete trigger removes it with
-- the app (migration 0110 explains the rule). settled is 0 until the archive's
-- live rows are all deleted: Insights reads only settled rows, so a crashed
-- run counts the rows it has not deleted yet from the live tables, not twice.
-- day is the UTC day (YYYY-MM-DD) of the records.
CREATE TABLE insight_summary (
    archive_id  TEXT NOT NULL,
    orbit_id    TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    day         TEXT NOT NULL,
    app_id      TEXT NOT NULL,
    kind        TEXT NOT NULL CHECK (kind IN ('assistant', 'flow')),
    source      TEXT NOT NULL,
    answers     INTEGER NOT NULL DEFAULT 0,
    runs        INTEGER NOT NULL DEFAULT 0,
    users       INTEGER NOT NULL DEFAULT 0,
    errors      INTEGER NOT NULL DEFAULT 0,
    duration_ms INTEGER NOT NULL DEFAULT 0,
    timed       INTEGER NOT NULL DEFAULT 0,
    tokens_in   INTEGER NOT NULL DEFAULT 0,
    tokens_out  INTEGER NOT NULL DEFAULT 0,
    cost_micros INTEGER NOT NULL DEFAULT 0,
    likes       INTEGER NOT NULL DEFAULT 0,
    dislikes    INTEGER NOT NULL DEFAULT 0,
    moderated   INTEGER NOT NULL DEFAULT 0,
    annotated   INTEGER NOT NULL DEFAULT 0,
    settled     INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (archive_id, app_id, source)
);
CREATE INDEX insight_summary_orbit ON insight_summary(orbit_id, day);
CREATE INDEX insight_summary_app ON insight_summary(app_id);

CREATE TRIGGER assistants_summary_cleanup AFTER DELETE ON assistants BEGIN
    DELETE FROM insight_summary WHERE app_id = OLD.id;
END;
CREATE TRIGGER flows_summary_cleanup AFTER DELETE ON flows BEGIN
    DELETE FROM insight_summary WHERE app_id = OLD.id;
END;
