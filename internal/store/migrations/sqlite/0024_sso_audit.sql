-- Single sign-on: an account can be linked to identities at the instance's OpenID Connect issuer.
CREATE TABLE account_identities (
    issuer        TEXT NOT NULL,
    subject       TEXT NOT NULL,
    account_id    TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    email         TEXT NOT NULL,
    created_at    INTEGER NOT NULL,
    last_login_at INTEGER NOT NULL,
    PRIMARY KEY (issuer, subject)
);
CREATE INDEX account_identities_account ON account_identities(account_id);

-- The audit page lists an orbit's entries newest first and filters by action.
CREATE INDEX audit_log_orbit_action ON audit_log(orbit_id, action, created_at);
