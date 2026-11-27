-- +goose Up

-- Sign-in is OIDC only, and a user's role comes from their IdP groups, mapped in the
-- environment (ADUANA_ROLE_<ROLE>_SG). The local Admin, passwords, MFA, the role mappings
-- kept in the database and roles set by hand all go.

-- The local Admin stays as a disabled row, so the audit log and what it created still
-- point at someone. An identity no IdP can produce keeps the row valid.
DELETE FROM sessions WHERE stage <> 'full' OR user_id IN (SELECT id FROM users WHERE is_local);
ALTER TABLE users DROP CONSTRAINT users_identity;
UPDATE users SET oidc_issuer = 'local', oidc_subject = id::text, disabled_at = coalesce(disabled_at, now())
WHERE is_local;

DROP INDEX users_single_local;
DROP INDEX users_oidc_identity;
ALTER TABLE users
  DROP COLUMN is_local,
  DROP COLUMN password_hash,
  DROP COLUMN must_change_password,
  DROP COLUMN totp_secret,
  DROP COLUMN totp_confirmed_at,
  DROP COLUMN totp_last_step,
  DROP COLUMN failed_logins,
  DROP COLUMN locked_until,
  DROP COLUMN role_source,
  ALTER COLUMN oidc_issuer SET NOT NULL,
  ALTER COLUMN oidc_subject SET NOT NULL,
  -- No role means no access: the IdP no longer puts them in a mapped group, or their
  -- role was deleted. They hold one again at their next sign-in, if a group maps.
  ALTER COLUMN role DROP NOT NULL,
  ALTER COLUMN role DROP DEFAULT,
  DROP CONSTRAINT users_role_fkey,
  ADD CONSTRAINT users_role_fkey FOREIGN KEY (role) REFERENCES roles (name) ON DELETE SET NULL;
CREATE UNIQUE INDEX users_oidc_identity ON users (oidc_issuer, oidc_subject);

ALTER TABLE sessions DROP COLUMN stage;

DROP TABLE recovery_codes, oidc_role_mappings;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN
  RAISE EXCEPTION 'going back would need the local Admin''s password and MFA, which are gone';
END $$;
-- +goose StatementEnd
