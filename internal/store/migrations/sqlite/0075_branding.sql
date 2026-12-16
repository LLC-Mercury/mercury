-- Workspace branding: one logo, name, accent colour and the "hide the Mercury
-- label" switch per orbit, applied to everything the orbit publishes. The logo
-- bytes live in blob storage (key branding/<orbit>/<sha256>); only the
-- pointer is kept here. A row exists only for orbits that set something.
CREATE TABLE orbit_branding (
    orbit_id    TEXT PRIMARY KEY REFERENCES orbits(id) ON DELETE CASCADE,
    brand_name  TEXT NOT NULL DEFAULT '',
    accent_hex  TEXT NOT NULL DEFAULT '',
    hide_label  INTEGER NOT NULL DEFAULT 0 CHECK (hide_label IN (0, 1)),
    logo_key    TEXT NOT NULL DEFAULT '',
    logo_mime   TEXT NOT NULL DEFAULT '',
    logo_size   INTEGER NOT NULL DEFAULT 0,
    logo_sha    TEXT NOT NULL DEFAULT '',
    updated_by  TEXT NOT NULL DEFAULT '',
    updated_at  INTEGER NOT NULL
);

-- Plans: may the orbit hide the Mercury label (a switch, like public_pages).
-- Existing plans keep the old behaviour, so they allow it.
ALTER TABLE plans ADD COLUMN hide_branding INTEGER NOT NULL DEFAULT 1 CHECK (hide_branding IN (0, 1));
