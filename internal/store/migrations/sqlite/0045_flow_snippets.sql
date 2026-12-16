-- Snippets: saved groups of flow nodes (with their inner connections and
-- settings) that can be inserted into any flow of the orbit. Secrets are
-- stripped before a snippet is stored. inputs_json lists the outside values
-- the fragment reads ([{ref, label}]); outputs_json the steps that end it.

CREATE TABLE flow_snippets (
    id           TEXT PRIMARY KEY,
    orbit_id     TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    description  TEXT NOT NULL DEFAULT '',
    icon         TEXT NOT NULL DEFAULT '',
    nodes_json   TEXT NOT NULL,
    edges_json   TEXT NOT NULL,
    inputs_json  TEXT NOT NULL DEFAULT '[]',
    outputs_json TEXT NOT NULL DEFAULT '[]',
    created_by   TEXT NOT NULL,
    created_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL
);
CREATE INDEX flow_snippets_orbit ON flow_snippets(orbit_id, updated_at DESC);
