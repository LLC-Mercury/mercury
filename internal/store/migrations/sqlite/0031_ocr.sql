-- Recognition of scans and pictures by a vision model.
--
-- The library's recognition model as JSON {"credential_id", "model"};
-- empty means recognition is off.
ALTER TABLE libraries ADD COLUMN ocr_json TEXT NOT NULL DEFAULT '';

-- Recognized text by orbit, model and picture hash: a reindex, a resumed
-- job or the same scan uploaded twice costs nothing. hash covers the
-- picture bytes of a page and the version of the recognition prompt.
CREATE TABLE ocr_cache (
    orbit_id   TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    model_key  TEXT NOT NULL,
    hash       TEXT NOT NULL,
    text       TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (orbit_id, model_key, hash)
) WITHOUT ROWID;
