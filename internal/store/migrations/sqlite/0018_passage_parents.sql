-- Parent-child passages and Q&A libraries.

-- A parent is a larger piece of a document (a section, a whole short
-- document, or a question with its answer). Only its children - the small
-- passages in `passages` - are embedded and searched; when a child matches,
-- the model is given the parent's text. Parents are written and deleted
-- together with their document's passages, in the same transaction.
CREATE TABLE passage_parents (
    id          INTEGER PRIMARY KEY,
    document_id TEXT NOT NULL REFERENCES documents(id) ON DELETE CASCADE,
    library_id  TEXT NOT NULL,
    position    INTEGER NOT NULL,
    page        INTEGER NOT NULL DEFAULT 0,
    content     TEXT NOT NULL,
    tokens      INTEGER NOT NULL
);
CREATE INDEX passage_parents_document ON passage_parents(document_id, position);

-- The parent of a child passage; NULL for plain passages. No REFERENCES:
-- parents and children of a document are always replaced or deleted
-- together (both cascade from documents), so a foreign key would only add a
-- check per row on large reindexes and an ordering constraint on deletes.
ALTER TABLE passages ADD COLUMN parent_id INTEGER;

-- phase refines status without rebuilding documents to widen its CHECK
-- (dropping that table would cascade-delete every passage): while a Q&A
-- library writes questions, status stays 'chunking' and phase is
-- 'generating'. The API reports that as the status "generating".
ALTER TABLE documents ADD COLUMN phase TEXT NOT NULL DEFAULT '';

-- kind is '' for a file cut by the library's settings, or 'qa' for an
-- imported CSV of question-answer pairs, which is never cut or generated.
ALTER TABLE documents ADD COLUMN kind TEXT NOT NULL DEFAULT '';

-- Question-answer pairs already generated, by orbit, model settings and
-- passage hash: a reindex or a resumed job costs nothing.
CREATE TABLE qa_cache (
    orbit_id   TEXT NOT NULL,
    model_key  TEXT NOT NULL,
    hash       TEXT NOT NULL,
    pairs_json TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (orbit_id, model_key, hash)
) WITHOUT ROWID;
