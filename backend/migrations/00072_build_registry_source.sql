-- +goose Up

-- A cluster's build registry can be one of the image registries (registry sources), so its
-- login is kept and rotated in one place. Its address is then where images are pushed, and
-- its login pushes them. Registries set before keep their own host and login.
ALTER TABLE registries
  ADD COLUMN source_id uuid REFERENCES registry_sources (id) ON DELETE RESTRICT,
  ALTER COLUMN host SET DEFAULT '',
  ALTER COLUMN username SET DEFAULT '',
  ALTER COLUMN password_cipher DROP NOT NULL,
  ALTER COLUMN password_dek DROP NOT NULL,
  ADD CONSTRAINT registries_login CHECK (source_id IS NOT NULL OR (host <> '' AND password_cipher IS NOT NULL AND password_dek IS NOT NULL));

-- +goose Down
DELETE FROM registries WHERE source_id IS NOT NULL;
ALTER TABLE registries
  DROP CONSTRAINT registries_login,
  DROP COLUMN source_id,
  ALTER COLUMN host DROP DEFAULT,
  ALTER COLUMN username DROP DEFAULT,
  ALTER COLUMN password_cipher SET NOT NULL,
  ALTER COLUMN password_dek SET NOT NULL;
