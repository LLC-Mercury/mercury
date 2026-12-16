-- External knowledge APIs: knowledge bases that live outside Mercury and are
-- searched over HTTP (see docs/external-knowledge.md). The API key is sealed
-- with the orbit data key (additional data "external_knowledge_apis:<id>").
CREATE TABLE external_knowledge_apis (
    id         TEXT PRIMARY KEY,
    orbit_id   TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    endpoint   TEXT NOT NULL,
    key_sealed BLOB,
    created_by TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX external_knowledge_apis_orbit ON external_knowledge_apis(orbit_id, created_at);
