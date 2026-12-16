-- A library is internal (documents indexed by Mercury) or external (searched
-- through an external knowledge API). external_json binds an external one:
-- {"api_id", "knowledge_id", "top_k", "score_threshold"}.
ALTER TABLE libraries ADD COLUMN kind TEXT NOT NULL DEFAULT 'internal';
ALTER TABLE libraries ADD COLUMN external_json TEXT NOT NULL DEFAULT '';
