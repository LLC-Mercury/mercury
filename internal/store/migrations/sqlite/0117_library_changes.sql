-- Which documents changed the passages of a library at each index_version.
-- A process that holds the library's in-memory search index at an older
-- version reads these rows and reloads only those documents; when a version is
-- missing here (pruned, or changed before this table existed) it rebuilds the
-- whole index. document_id '' means "anything may have changed".
CREATE TABLE library_changes (
    library_id  TEXT NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    version     INTEGER NOT NULL,
    document_id TEXT NOT NULL,
    PRIMARY KEY (library_id, version, document_id)
);
