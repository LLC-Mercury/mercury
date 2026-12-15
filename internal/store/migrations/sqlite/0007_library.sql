-- Stage 2: libraries (knowledge bases), their documents and passages.

-- credential_id + embedding_model choose the embedding model. Without one the
-- library still works, searching by words only. dims is fixed by the first
-- embedding; changing the model needs a full reindex.
CREATE TABLE libraries (
    id              TEXT PRIMARY KEY,
    orbit_id        TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    name            TEXT NOT NULL,
    description     TEXT NOT NULL DEFAULT '',
    credential_id   TEXT REFERENCES provider_credentials(id) ON DELETE SET NULL,
    embedding_model TEXT NOT NULL DEFAULT '',
    dims            INTEGER NOT NULL DEFAULT 0,
    -- bumped whenever searchable passages change, so every process
    -- rebuilds its in-memory index
    index_version   INTEGER NOT NULL DEFAULT 0,
    chunk_json      TEXT NOT NULL DEFAULT '{}',
    search_json     TEXT NOT NULL DEFAULT '{}',
    created_by      TEXT NOT NULL,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL
);
CREATE INDEX libraries_orbit ON libraries(orbit_id, created_at);

-- An uploaded file. The bytes live on disk under files/, named by sha256,
-- so the same file uploaded twice is stored once.
CREATE TABLE documents (
    id          TEXT PRIMARY KEY,
    library_id  TEXT NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    orbit_id    TEXT NOT NULL,
    name        TEXT NOT NULL,
    mime        TEXT NOT NULL DEFAULT '',
    size        INTEGER NOT NULL,
    sha256      TEXT NOT NULL,
    status      TEXT NOT NULL CHECK (status IN ('queued', 'parsing', 'chunking', 'embedding', 'ready', 'paused', 'error')),
    error       TEXT NOT NULL DEFAULT '',
    enabled     INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    pages       INTEGER NOT NULL DEFAULT 0,
    empty_pages INTEGER NOT NULL DEFAULT 0,
    chars       INTEGER NOT NULL DEFAULT 0,
    passages    INTEGER NOT NULL DEFAULT 0,
    tokens      INTEGER NOT NULL DEFAULT 0,
    done        INTEGER NOT NULL DEFAULT 0,
    -- bumped by every reindex, pause or resume: a job working on an older
    -- generation stops without writing
    generation  INTEGER NOT NULL DEFAULT 0,
    created_by  TEXT NOT NULL,
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
);
CREATE INDEX documents_library ON documents(library_id, created_at DESC);
CREATE INDEX documents_sha ON documents(sha256);

-- A passage is one searchable piece of a document. vec is the embedding as
-- int8 (times scale), bits its signs for the fast first pass of the search.
CREATE TABLE passages (
    id          INTEGER PRIMARY KEY,
    document_id TEXT NOT NULL REFERENCES documents(id) ON DELETE CASCADE,
    library_id  TEXT NOT NULL,
    position    INTEGER NOT NULL,
    page        INTEGER NOT NULL DEFAULT 0,
    content     TEXT NOT NULL,
    tokens      INTEGER NOT NULL,
    hash        TEXT NOT NULL,
    enabled     INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    edited      INTEGER NOT NULL DEFAULT 0 CHECK (edited IN (0, 1)),
    hits        INTEGER NOT NULL DEFAULT 0,
    vec         BLOB,
    bits        BLOB,
    scale       REAL NOT NULL DEFAULT 0
);
CREATE INDEX passages_document ON passages(document_id, position);
CREATE INDEX passages_library ON passages(library_id);

-- Word search. terms holds stemmed words plus a library marker, so a search
-- stays inside its libraries without reading other rows.
CREATE VIRTUAL TABLE passages_fts USING fts5(terms, content='', contentless_delete=1, tokenize='unicode61 remove_diacritics 2');

CREATE TRIGGER passages_fts_delete AFTER DELETE ON passages BEGIN
    DELETE FROM passages_fts WHERE rowid = old.id;
END;

-- Embeddings already paid for, by orbit, model and text hash: a re-upload,
-- a reindex or a paused job resumed costs nothing.
CREATE TABLE embedding_cache (
    orbit_id   TEXT NOT NULL,
    model_key  TEXT NOT NULL,
    hash       TEXT NOT NULL,
    vec        BLOB NOT NULL,
    scale      REAL NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (orbit_id, model_key, hash)
) WITHOUT ROWID;

-- Which passages an answer used, shown under the answer.
ALTER TABLE messages ADD COLUMN citations_json TEXT NOT NULL DEFAULT '[]';
