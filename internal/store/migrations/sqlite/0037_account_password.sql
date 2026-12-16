-- Whether the person chose a password themselves. Accounts made by single
-- sign-on hold a random unusable hash and keep this empty until they set a
-- first password; every other account counts from when it was created.
ALTER TABLE accounts ADD COLUMN password_set_at INTEGER;
UPDATE accounts SET password_set_at = created_at
 WHERE id NOT IN (SELECT account_id FROM account_identities);
