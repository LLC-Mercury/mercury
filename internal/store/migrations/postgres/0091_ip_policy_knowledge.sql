-- IP policies may guard the access point 'knowledge' (a knowledge API key;
-- app_id is the key's ID). The CHECK is changed in place (SQLite rebuilt the table).
ALTER TABLE ip_policy_apps DROP CONSTRAINT ip_policy_apps_access_point_check;
ALTER TABLE ip_policy_apps ADD CONSTRAINT ip_policy_apps_access_point_check
    CHECK (access_point IN ('web', 'api', 'mcp', 'webhook', 'endpoint', 'knowledge'));
