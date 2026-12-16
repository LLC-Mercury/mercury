-- Per-app content moderation settings. app_id is an assistant or a flow id
-- (ids are unique across both), so the row has no foreign key; it is removed
-- with the orbit. The bearer key of the "api" provider is stored encrypted
-- with the orbit's data key and is never returned.
CREATE TABLE app_moderation (
    app_id        TEXT PRIMARY KEY,
    orbit_id      TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    input_enabled BIGINT NOT NULL DEFAULT 0,
    output_enabled BIGINT NOT NULL DEFAULT 0,
    provider      TEXT NOT NULL DEFAULT 'keywords' CHECK (provider IN ('keywords', 'model', 'api')),
    keywords_json TEXT NOT NULL DEFAULT '[]',
    credential_id TEXT NOT NULL DEFAULT '',
    model         TEXT NOT NULL DEFAULT '',
    api_url       TEXT NOT NULL DEFAULT '',
    api_key_enc   BYTEA,
    preset        TEXT NOT NULL DEFAULT '',
    fail_closed   BIGINT NOT NULL DEFAULT 0,
    updated_by    TEXT NOT NULL DEFAULT '',
    updated_at    BIGINT NOT NULL
);
CREATE INDEX app_moderation_orbit ON app_moderation(orbit_id);
