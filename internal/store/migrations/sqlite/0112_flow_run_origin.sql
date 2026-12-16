-- Where a run came from, beyond its source: origin is 'console' when a signed-in
-- person started it from the console, otherwise ''. A run that goes on in the
-- background (after a wait is answered, or on a worker process) has no request
-- any more, so the console marker that lets debug plugins run is put back from
-- this column; runs of any other origin never get it.
ALTER TABLE flow_runs ADD COLUMN origin TEXT NOT NULL DEFAULT '';
