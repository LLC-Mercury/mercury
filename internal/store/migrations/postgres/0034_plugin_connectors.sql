-- Connectors of the kind 'plugin' (a WASM plugin that gives tools). The CHECK
-- is changed in place (SQLite rebuilt the table).
ALTER TABLE connectors DROP CONSTRAINT connectors_kind_check;
ALTER TABLE connectors ADD CONSTRAINT connectors_kind_check
    CHECK (kind IN ('openapi', 'mcp', 'mcp-stdio', 'web_search', 'flow', 'plugin'));

-- Which orbit uploaded which plugin module: an orbit may only connect a module
-- it uploaded itself (files are shared by hash, uploads are not).
CREATE TABLE plugin_uploads (
    orbit_id    TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    sha256      TEXT NOT NULL,
    size        BIGINT NOT NULL,
    manifest    TEXT NOT NULL DEFAULT '',
    uploaded_by TEXT NOT NULL,
    created_at  BIGINT NOT NULL,
    PRIMARY KEY (orbit_id, sha256)
);
CREATE INDEX plugin_uploads_created ON plugin_uploads(created_at);
