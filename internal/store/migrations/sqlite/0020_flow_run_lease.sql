-- The lease of a running run, in Unix milliseconds: the process running it
-- renews it while the run goes on. Several processes may share the
-- database (api and worker, replicas), so a run still leased belongs to a
-- live process; one whose lease ran out lost its process and is marked
-- interrupted. Only meaningful while status is 'running'.
ALTER TABLE flow_runs ADD COLUMN lease_until INTEGER;
