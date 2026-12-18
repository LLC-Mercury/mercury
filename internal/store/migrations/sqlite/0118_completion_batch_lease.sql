ALTER TABLE completion_batches ADD COLUMN run_token TEXT NOT NULL DEFAULT '';
ALTER TABLE completion_batches ADD COLUMN lease_until INTEGER NOT NULL DEFAULT 0;
ALTER TABLE completion_batches ADD COLUMN stop_requested INTEGER NOT NULL DEFAULT 0;
