-- Templates people publish from their own assistants and flows. A template is
-- a blueprint (the app export format, with secrets stripped) plus a gallery
-- card. scope 'orbit' is visible to the members of orbit_id; scope 'instance'
-- to every orbit on the server (only operators publish there). Publishing the
-- same app again to the same scope updates the row and raises version.

CREATE TABLE user_templates (
    id            TEXT PRIMARY KEY,
    scope         TEXT NOT NULL CHECK (scope IN ('orbit', 'instance')),
    orbit_id      TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    source_app_id TEXT NOT NULL,
    kind          TEXT NOT NULL CHECK (kind IN ('assistant', 'flow', 'chat_flow')),
    category      TEXT NOT NULL,
    icon          TEXT NOT NULL DEFAULT '',
    title_json    TEXT NOT NULL, -- {"ru":"...","en":"..."}
    descr_json    TEXT NOT NULL,
    tags_json     TEXT NOT NULL DEFAULT '[]', -- [{"ru":"...","en":"..."}]
    needs_json    TEXT NOT NULL DEFAULT '[]', -- ["chat_model","knowledge_base"]
    library_json  TEXT NOT NULL DEFAULT '',   -- the knowledge base to create, or empty
    blueprint     TEXT NOT NULL,              -- the blueprint as JSON
    author_id     TEXT NOT NULL,
    version       INTEGER NOT NULL DEFAULT 1,
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL
);
CREATE UNIQUE INDEX user_templates_source ON user_templates(scope, orbit_id, source_app_id);
CREATE INDEX user_templates_orbit ON user_templates(orbit_id, scope, updated_at);
CREATE INDEX user_templates_scope ON user_templates(scope, updated_at);
