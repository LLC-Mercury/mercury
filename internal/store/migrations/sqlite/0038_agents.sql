-- Agents as a first-class section. An agent is an assistant whose config has
-- kind "agent" (profile, strategy and skills live in that JSON), so it needs no
-- table of its own. These two tables hold what does not fit in the config:
-- the orbit's skills (open SKILL.md format) and the small files attached to an agent.

-- A skill: a name and description the agent always sees, and a Markdown body
-- (with optional extra text files) it loads on demand with load_skill.
CREATE TABLE agent_skills (
    id          TEXT PRIMARY KEY,
    orbit_id    TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    description TEXT NOT NULL,
    body        TEXT NOT NULL,
    files_json  TEXT NOT NULL DEFAULT '[]', -- [{"path":"reference/api.md","content":"..."}]
    created_by  TEXT NOT NULL,
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL,
    UNIQUE (orbit_id, name)
);

-- A file given to an agent as context. The original is in blob storage under
-- blob_key; content is what was read from it, which goes into the agent's prompt.
CREATE TABLE agent_files (
    id           TEXT PRIMARY KEY,
    assistant_id TEXT NOT NULL REFERENCES assistants(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    size         INTEGER NOT NULL,
    blob_key     TEXT NOT NULL,
    content      TEXT NOT NULL DEFAULT '',
    created_by   TEXT NOT NULL,
    created_at   INTEGER NOT NULL
);
CREATE INDEX agent_files_assistant ON agent_files(assistant_id, created_at);
