-- What an orbit installed from the marketplace catalog. entry_id is the id of
-- the catalog entry (not a foreign key: catalogs come and go); ref_kind says
-- what was made: a connector (ref_id is its id), an app (made from a template)
-- or a bundle. Installing the same entry again replaces the row.
CREATE TABLE marketplace_installs (
    orbit_id     TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    entry_id     TEXT NOT NULL,
    kind         TEXT NOT NULL,
    version      TEXT NOT NULL,
    ref_kind     TEXT NOT NULL,
    ref_id       TEXT NOT NULL DEFAULT '',
    ref_name     TEXT NOT NULL DEFAULT '',
    installed_by TEXT NOT NULL,
    installed_at INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL,
    PRIMARY KEY (orbit_id, entry_id)
);
