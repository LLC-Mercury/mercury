-- IP policies: named allowlists of addresses and CIDR ranges that an orbit's
-- admins attach to the access points of an app. An access point with no policy
-- is open; with one or more, a request must come from an address in any of
-- them. app_id is an assistant or a flow (no foreign key: two tables); rows of
-- a deleted app are harmless and are ignored when listing.
CREATE TABLE ip_policies (
    id           TEXT PRIMARY KEY,
    orbit_id     TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    note         TEXT NOT NULL DEFAULT '',
    entries_json TEXT NOT NULL, -- [{"cidr":"10.0.0.0/8","note":"office"}]
    created_by   TEXT NOT NULL,
    created_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL
);
CREATE UNIQUE INDEX ip_policies_name ON ip_policies(orbit_id, name);

CREATE TABLE ip_policy_apps (
    policy_id    TEXT NOT NULL REFERENCES ip_policies(id) ON DELETE CASCADE,
    app_id       TEXT NOT NULL,
    orbit_id     TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    access_point TEXT NOT NULL CHECK (access_point IN ('web', 'api', 'mcp', 'webhook')),
    created_at   INTEGER NOT NULL,
    PRIMARY KEY (policy_id, app_id, access_point)
);
CREATE INDEX ip_policy_apps_app ON ip_policy_apps(app_id, access_point);
CREATE INDEX ip_policy_apps_orbit ON ip_policy_apps(orbit_id);
