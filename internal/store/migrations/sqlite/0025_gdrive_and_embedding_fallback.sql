-- Google Drive sources and the embedding fallback.
--
-- A fallback embedding provider and model of a library, as JSON
-- {"credential_id", "model", "compatible"}; empty means none. It is used
-- only when the primary provider is down, and only if the person said the
-- two serve the same model (their vectors are then interchangeable).
ALTER TABLE libraries ADD COLUMN embedding_fallback_json TEXT NOT NULL DEFAULT '';

-- library_sources.kind gets 'gdrive'. SQLite cannot change a CHECK, so the
-- table is rebuilt. Dropping it would cascade to the documents that point
-- at it (foreign keys are on), so their links are set aside first and put
-- back after the rebuild; the rows themselves are never touched.
CREATE TEMP TABLE document_sources AS SELECT id, source_id FROM documents WHERE source_id IS NOT NULL;
UPDATE documents SET source_id = NULL WHERE source_id IS NOT NULL;

CREATE TABLE library_sources_new (
    id            TEXT PRIMARY KEY,
    orbit_id      TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    library_id    TEXT NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    kind          TEXT NOT NULL CHECK (kind IN ('web', 'notion', 'gdrive')),
    name          TEXT NOT NULL,
    -- web: url, limits, filters; notion: root pages; gdrive: folders, filters.
    -- Never a secret.
    config_json   TEXT NOT NULL DEFAULT '{}',
    -- the Notion token or the Google service-account key, sealed with the
    -- orbit data key (additional data "library_sources:<id>")
    secret_sealed BLOB,
    schedule      TEXT NOT NULL DEFAULT 'off' CHECK (schedule IN ('off', 'daily', 'weekly')),
    status        TEXT NOT NULL DEFAULT 'idle' CHECK (status IN ('idle', 'syncing', 'error')),
    error         TEXT NOT NULL DEFAULT '',
    pages         INTEGER NOT NULL DEFAULT 0,
    result_json   TEXT NOT NULL DEFAULT '{}',
    last_sync_at  INTEGER,
    next_sync_at  INTEGER,
    created_by    TEXT NOT NULL,
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL
);
INSERT INTO library_sources_new SELECT id, orbit_id, library_id, kind, name, config_json, secret_sealed, schedule, status, error,
    pages, result_json, last_sync_at, next_sync_at, created_by, created_at, updated_at FROM library_sources;
DROP TABLE library_sources;
ALTER TABLE library_sources_new RENAME TO library_sources;
CREATE INDEX library_sources_library ON library_sources(library_id, created_at);
CREATE INDEX library_sources_due ON library_sources(next_sync_at) WHERE next_sync_at IS NOT NULL;

UPDATE documents SET source_id = (SELECT source_id FROM temp.document_sources s WHERE s.id = documents.id)
    WHERE id IN (SELECT id FROM temp.document_sources);
DROP TABLE temp.document_sources;
