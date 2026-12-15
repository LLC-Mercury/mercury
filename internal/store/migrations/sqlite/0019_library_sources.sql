-- Sources of a library: a website crawled page by page, or a Notion
-- workspace read through an internal integration. Each fetched page becomes
-- one document; a sync adds new pages, reindexes changed ones and removes
-- pages that are gone.
CREATE TABLE library_sources (
    id            TEXT PRIMARY KEY,
    orbit_id      TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    library_id    TEXT NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    kind          TEXT NOT NULL CHECK (kind IN ('web', 'notion')),
    name          TEXT NOT NULL,
    -- web: url, limits, filters; notion: root pages. Never the token.
    config_json   TEXT NOT NULL DEFAULT '{}',
    -- the Notion token, sealed with the orbit data key
    -- (additional data "library_sources:<id>")
    secret_sealed BLOB,
    schedule      TEXT NOT NULL DEFAULT 'off' CHECK (schedule IN ('off', 'daily', 'weekly')),
    status        TEXT NOT NULL DEFAULT 'idle' CHECK (status IN ('idle', 'syncing', 'error')),
    error         TEXT NOT NULL DEFAULT '',
    -- pages fetched so far while syncing; documents of the source after it
    pages         INTEGER NOT NULL DEFAULT 0,
    -- counts of the last sync: added, updated, unchanged, removed, skipped, failed
    result_json   TEXT NOT NULL DEFAULT '{}',
    last_sync_at  INTEGER,
    -- when the schedule fires next; claimed with a compare-and-set
    next_sync_at  INTEGER,
    created_by    TEXT NOT NULL,
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL
);
CREATE INDEX library_sources_library ON library_sources(library_id, created_at);
CREATE INDEX library_sources_due ON library_sources(next_sync_at) WHERE next_sync_at IS NOT NULL;

-- A document made by a source: source_ref is the canonical URL or the
-- Notion page id, source_hash the hash of the fetched text. The code
-- deletes a source's documents together with the source (files and the
-- search index need it); the foreign key is a safety net.
ALTER TABLE documents ADD COLUMN source_id TEXT REFERENCES library_sources(id) ON DELETE CASCADE;
ALTER TABLE documents ADD COLUMN source_ref TEXT;
ALTER TABLE documents ADD COLUMN source_hash TEXT;
CREATE INDEX documents_source ON documents(source_id, source_ref);
