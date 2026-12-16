-- Content moderation marks on turns and runs. moderated says which side was
-- flagged: '' (not flagged), 'input' (the question was refused) or 'output'
-- (the answer was replaced by the app's preset reply). moderation_note holds
-- the reason the checker gave or, when the checker itself failed, its error.
ALTER TABLE messages ADD COLUMN moderated TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN moderation_note TEXT NOT NULL DEFAULT '';
ALTER TABLE flow_runs ADD COLUMN moderated TEXT NOT NULL DEFAULT '';
ALTER TABLE flow_runs ADD COLUMN moderation_note TEXT NOT NULL DEFAULT '';
