-- Non-secret provider settings besides the key: the Yandex Cloud folder,
-- the GigaChat access scope. JSON object of strings.
ALTER TABLE provider_credentials ADD COLUMN options_json TEXT NOT NULL DEFAULT '{}';

-- Per-orbit settings. local_only: prompts may only go to providers in the
-- local network (Ollama, LM Studio, vLLM), never to cloud APIs. The default
-- model is what new assistants start with.
CREATE TABLE orbit_settings (
    orbit_id              TEXT PRIMARY KEY REFERENCES orbits(id) ON DELETE CASCADE,
    local_only            INTEGER NOT NULL DEFAULT 0 CHECK (local_only IN (0, 1)),
    default_credential_id TEXT REFERENCES provider_credentials(id) ON DELETE SET NULL,
    default_model         TEXT NOT NULL DEFAULT '',
    updated_by TEXT NOT NULL,
    updated_at INTEGER NOT NULL
);
