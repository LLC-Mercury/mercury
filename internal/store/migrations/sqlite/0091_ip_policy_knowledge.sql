-- IP policies may guard the access point 'knowledge' (a knowledge API key;
-- app_id is the key's ID). SQLite cannot change a CHECK constraint, so the
-- table is rebuilt with the same columns, data and indexes (as in 0083).
CREATE TABLE ip_policy_apps_new (
    policy_id    TEXT NOT NULL REFERENCES ip_policies(id) ON DELETE CASCADE,
    app_id       TEXT NOT NULL,
    orbit_id     TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    access_point TEXT NOT NULL CHECK (access_point IN ('web', 'api', 'mcp', 'webhook', 'endpoint', 'knowledge')),
    created_at   INTEGER NOT NULL,
    PRIMARY KEY (policy_id, app_id, access_point)
);
INSERT INTO ip_policy_apps_new (policy_id, app_id, orbit_id, access_point, created_at)
SELECT policy_id, app_id, orbit_id, access_point, created_at FROM ip_policy_apps;
DROP TABLE ip_policy_apps;
ALTER TABLE ip_policy_apps_new RENAME TO ip_policy_apps;
CREATE INDEX ip_policy_apps_app ON ip_policy_apps(app_id, access_point);
CREATE INDEX ip_policy_apps_orbit ON ip_policy_apps(orbit_id);
