-- Spend: model prices, the cost of each answer, monthly totals and limits.
-- Money is kept as integer micro-dollars (1/1 000 000 USD); a price per
-- million tokens in dollars is exactly micro-dollars per token.

-- source = provider: read from the provider's model list, refreshed with it;
-- source = manual: entered by an admin, never overwritten automatically.
CREATE TABLE model_prices (
    credential_id TEXT NOT NULL REFERENCES provider_credentials(id) ON DELETE CASCADE,
    model         TEXT NOT NULL,
    input_per_m   DOUBLE PRECISION NOT NULL CHECK (input_per_m >= 0),
    output_per_m  DOUBLE PRECISION NOT NULL CHECK (output_per_m >= 0),
    source        TEXT NOT NULL CHECK (source IN ('provider', 'manual')),
    updated_at    BIGINT NOT NULL,
    PRIMARY KEY (credential_id, model)
);

-- NULL when the model had no price at the time of the answer.
ALTER TABLE messages ADD COLUMN cost_micros BIGINT;

-- Running totals per month (UTC, "2026-12"), assistant and source
-- (console, web, api). assistant_id has no foreign key on purpose: the
-- money was spent even if the assistant is deleted later.
CREATE TABLE orbit_usage (
    orbit_id     TEXT NOT NULL REFERENCES orbits(id) ON DELETE CASCADE,
    month        TEXT NOT NULL,
    assistant_id TEXT NOT NULL,
    source       TEXT NOT NULL,
    messages     BIGINT NOT NULL DEFAULT 0,
    unpriced     BIGINT NOT NULL DEFAULT 0,
    tokens_in    BIGINT NOT NULL DEFAULT 0,
    tokens_out   BIGINT NOT NULL DEFAULT 0,
    cost_micros  BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (orbit_id, month, assistant_id, source)
);

CREATE TABLE orbit_budgets (
    orbit_id             TEXT PRIMARY KEY REFERENCES orbits(id) ON DELETE CASCADE,
    monthly_limit_micros BIGINT NOT NULL CHECK (monthly_limit_micros >= 0),
    updated_by           TEXT NOT NULL,
    updated_at           BIGINT NOT NULL
);
