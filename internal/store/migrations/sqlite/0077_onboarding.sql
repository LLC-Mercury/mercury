-- The "Get started" card: whether a person collapsed or dismissed it, per
-- orbit. The tasks themselves are computed from real data, not stored.
CREATE TABLE onboarding_state (
    orbit_id   TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    state      TEXT NOT NULL CHECK (state IN ('collapsed', 'dismissed')),
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (orbit_id, account_id)
);
