-- A published flow can be a tool: connectors get the kind 'flow' (config_json
-- holds flow_id). PostgreSQL changes the CHECK in place; SQLite had to rebuild
-- the table (migrations/sqlite/0013).
ALTER TABLE connectors DROP CONSTRAINT connectors_kind_check;
ALTER TABLE connectors ADD CONSTRAINT connectors_kind_check CHECK (kind IN ('openapi', 'mcp', 'web_search', 'flow'));
