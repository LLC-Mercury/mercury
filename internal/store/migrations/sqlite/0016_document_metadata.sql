-- Metadata of a document: key -> value pairs people set (department, year)
-- or a source fills in (url, title). Search can filter on them.
ALTER TABLE documents ADD COLUMN metadata_json TEXT NOT NULL DEFAULT '{}';
