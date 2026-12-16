-- Tags for apps. A tag belongs to an orbit; its name is unique there without
-- regard to case (name_key is the lower-cased name). An assistant (of any kind)
-- or a flow can carry several tags. The links are in two tables so each has a
-- real foreign key: deleting an app, a tag or the orbit removes the links.
CREATE TABLE app_tags (
    id         TEXT PRIMARY KEY,
    orbit_id   TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    name_key   TEXT NOT NULL,
    color      TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    UNIQUE (orbit_id, name_key)
);

CREATE TABLE assistant_tags (
    assistant_id TEXT NOT NULL REFERENCES assistants(id) ON DELETE CASCADE,
    tag_id       TEXT NOT NULL REFERENCES app_tags(id) ON DELETE CASCADE,
    PRIMARY KEY (assistant_id, tag_id)
);
CREATE INDEX assistant_tags_tag ON assistant_tags(tag_id);

CREATE TABLE flow_tags (
    flow_id TEXT NOT NULL REFERENCES flows(id) ON DELETE CASCADE,
    tag_id  TEXT NOT NULL REFERENCES app_tags(id) ON DELETE CASCADE,
    PRIMARY KEY (flow_id, tag_id)
);
CREATE INDEX flow_tags_tag ON flow_tags(tag_id);
