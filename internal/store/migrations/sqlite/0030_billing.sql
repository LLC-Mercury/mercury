-- Plans, quotas and billing for operators who host Mercury for others.
-- A limit of 0 means "no limit". Money is integer micro-dollars, like spend.

CREATE TABLE plans (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL UNIQUE COLLATE NOCASE,
    description     TEXT NOT NULL DEFAULT '',
    max_members     INTEGER NOT NULL DEFAULT 0 CHECK (max_members >= 0),
    max_assistants  INTEGER NOT NULL DEFAULT 0 CHECK (max_assistants >= 0), -- assistants and flows together
    max_storage_mb  INTEGER NOT NULL DEFAULT 0 CHECK (max_storage_mb >= 0),
    max_documents   INTEGER NOT NULL DEFAULT 0 CHECK (max_documents >= 0),
    max_spend_micros INTEGER NOT NULL DEFAULT 0 CHECK (max_spend_micros >= 0), -- per month
    max_runs        INTEGER NOT NULL DEFAULT 0 CHECK (max_runs >= 0),          -- model answers and runs per month
    max_api_keys    INTEGER NOT NULL DEFAULT 0 CHECK (max_api_keys >= 0),
    public_pages    INTEGER NOT NULL DEFAULT 1 CHECK (public_pages IN (0, 1)),
    stripe_price_id TEXT NOT NULL DEFAULT '',
    is_default      INTEGER NOT NULL DEFAULT 0 CHECK (is_default IN (0, 1)),
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL
);
-- At most one default plan.
CREATE UNIQUE INDEX plans_one_default ON plans(is_default) WHERE is_default = 1;

-- An orbit without a row (or with plan_id NULL) follows the default plan.
CREATE TABLE orbit_billing (
    orbit_id               TEXT PRIMARY KEY REFERENCES orbits(id) ON DELETE CASCADE,
    plan_id                TEXT REFERENCES plans(id) ON DELETE SET NULL,
    stripe_customer_id     TEXT NOT NULL DEFAULT '',
    stripe_subscription_id TEXT NOT NULL DEFAULT '',
    updated_at             INTEGER NOT NULL
);
CREATE INDEX orbit_billing_sub ON orbit_billing(stripe_subscription_id) WHERE stripe_subscription_id <> '';
CREATE INDEX orbit_billing_customer ON orbit_billing(stripe_customer_id) WHERE stripe_customer_id <> '';

-- Stripe event ids already handled (webhooks are delivered at least once).
CREATE TABLE stripe_events (
    id         TEXT PRIMARY KEY,
    type       TEXT NOT NULL,
    created_at INTEGER NOT NULL
);
