-- Text generator batches started through the Service API remember which API
-- key started them, so the number of batches running at once is limited per key
-- (batches of the public page and the console are limited per person).
ALTER TABLE completion_batches ADD COLUMN key_id TEXT NOT NULL DEFAULT '';
CREATE INDEX completion_batches_key ON completion_batches(assistant_id, key_id, status);
