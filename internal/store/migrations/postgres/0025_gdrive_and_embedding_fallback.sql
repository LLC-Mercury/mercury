-- Google Drive sources and the embedding fallback.
--
-- A fallback embedding provider and model of a library, as JSON
-- {"credential_id", "model", "compatible"}; empty means none. It is used
-- only when the primary provider is down, and only if the person said the
-- two serve the same model (their vectors are then interchangeable).
ALTER TABLE libraries ADD COLUMN embedding_fallback_json TEXT NOT NULL DEFAULT '';

-- library_sources.kind gets 'gdrive'. PostgreSQL changes the CHECK in place;
-- SQLite had to rebuild the table (migrations/sqlite/0025).
ALTER TABLE library_sources DROP CONSTRAINT library_sources_kind_check;
ALTER TABLE library_sources ADD CONSTRAINT library_sources_kind_check CHECK (kind IN ('web', 'notion', 'gdrive'));
