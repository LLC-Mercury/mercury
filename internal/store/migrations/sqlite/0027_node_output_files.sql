-- A step output over 64 KB is kept in a file in the data directory
-- (<data>/flow-outputs/<run id>/<node run id>.json); node_runs keeps a short
-- preview in outputs_json plus where the full JSON is and how big it is.
-- outputs_ref is the file's path under flow-outputs, empty when there is none.
ALTER TABLE node_runs ADD COLUMN outputs_ref TEXT NOT NULL DEFAULT '';
ALTER TABLE node_runs ADD COLUMN outputs_size INTEGER NOT NULL DEFAULT 0;
