-- Stage 5: app pages (Launchpad), feedback, annotations and log retention.

-- Flows get a public page like assistants.
ALTER TABLE flows ADD COLUMN public_code TEXT;
ALTER TABLE flows ADD COLUMN public_enabled BIGINT NOT NULL DEFAULT 0;
CREATE UNIQUE INDEX flows_public_code ON flows(public_code) WHERE public_code IS NOT NULL;

-- How an app looks and behaves outside the console: title, colour, starter
-- questions, who may open the page, feedback, annotations. app_id is an
-- assistant or a flow; triggers below remove the row with the app.
CREATE TABLE sites (
    app_id        TEXT PRIMARY KEY,
    orbit_id      TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    settings_json TEXT NOT NULL,
    updated_by    TEXT NOT NULL,
    updated_at    BIGINT NOT NULL
);

-- A like or dislike of one answer: target_id is a message or a flow run.
CREATE TABLE feedback (
    target_id  TEXT PRIMARY KEY,
    app_id     TEXT NOT NULL,
    orbit_id   TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    rating     BIGINT NOT NULL CHECK (rating IN (-1, 1)),
    comment    TEXT NOT NULL DEFAULT '',
    author     TEXT NOT NULL,
    created_at BIGINT NOT NULL
);
CREATE INDEX feedback_app ON feedback(app_id, created_at);
CREATE INDEX feedback_orbit ON feedback(orbit_id, created_at);

-- A ready answer to a question. When annotations are on, a close enough
-- question gets this answer at once, without calling the model.
CREATE TABLE annotations (
    id          TEXT PRIMARY KEY,
    orbit_id    TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    app_id      TEXT NOT NULL,
    question    TEXT NOT NULL,
    answer      TEXT NOT NULL,
    hits        BIGINT NOT NULL DEFAULT 0,
    last_hit_at BIGINT,
    created_by  TEXT NOT NULL,
    created_at  BIGINT NOT NULL,
    updated_at  BIGINT NOT NULL
);
CREATE INDEX annotations_app ON annotations(app_id, updated_at DESC);

ALTER TABLE messages ADD COLUMN annotation_id TEXT;
CREATE INDEX messages_created ON messages(created_at);
CREATE INDEX flow_runs_orbit ON flow_runs(orbit_id, created_at);

CREATE FUNCTION launch_cleanup() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM sites WHERE app_id = OLD.id;
    DELETE FROM feedback WHERE app_id = OLD.id;
    DELETE FROM annotations WHERE app_id = OLD.id;
    RETURN OLD;
END $$;
CREATE TRIGGER assistants_launch_cleanup AFTER DELETE ON assistants FOR EACH ROW EXECUTE FUNCTION launch_cleanup();
CREATE TRIGGER flows_launch_cleanup AFTER DELETE ON flows FOR EACH ROW EXECUTE FUNCTION launch_cleanup();

-- How long conversations and runs are kept; 0 keeps them forever.
CREATE TABLE orbit_retention (
    orbit_id   TEXT PRIMARY KEY REFERENCES orbits(id) ON DELETE CASCADE,
    log_days   BIGINT NOT NULL CHECK (log_days >= 0),
    updated_by TEXT NOT NULL,
    updated_at BIGINT NOT NULL
);
