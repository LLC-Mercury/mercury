-- The Python libraries the operator wants in the server's managed virtual
-- environment (see internal/pyruntime). The environment itself lives in the
-- data directory; this list is what lets it be rebuilt from nothing.
CREATE TABLE python_packages (
    name       TEXT PRIMARY KEY,  -- normalized (lower case, runs of - _ . become -)
    spec       TEXT NOT NULL,     -- what pip is given: name[extras] and version specifiers
    added_by   TEXT NOT NULL DEFAULT '',
    created_at BIGINT NOT NULL
);
