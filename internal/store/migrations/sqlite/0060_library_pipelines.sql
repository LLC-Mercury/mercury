-- Knowledge pipelines: the ordered steps that turn an uploaded file into
-- indexed passages (extract, clean, split, model step, metadata, embed).
-- Every save adds a version; the highest version of a library is the one in
-- force. A library with no row uses the default pipeline, derived from its
-- chunk settings, which does exactly what indexing did before pipelines.
CREATE TABLE library_pipelines (
    library_id TEXT NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    version    INTEGER NOT NULL,
    steps_json TEXT NOT NULL,
    created_by TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (library_id, version)
);
