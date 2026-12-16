-- The pipeline version a document was last processed with (0: the default
-- pipeline), and the metadata the pipeline added to each passage (JSON
-- object; empty when none).
ALTER TABLE documents ADD COLUMN pipeline_version BIGINT NOT NULL DEFAULT 0;
ALTER TABLE passages ADD COLUMN metadata_json TEXT NOT NULL DEFAULT '';
