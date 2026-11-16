-- +goose Up

-- Sign-in for registries that need it, used only to list the image's tags. The password is
-- envelope-encrypted like other secrets and never returned.
ALTER TABLE app_auto_deploy
  ADD COLUMN registry_username        text NOT NULL DEFAULT '',
  ADD COLUMN registry_password_cipher bytea,
  ADD COLUMN registry_password_dek    bytea;

-- +goose Down
ALTER TABLE app_auto_deploy
  DROP COLUMN registry_username,
  DROP COLUMN registry_password_cipher,
  DROP COLUMN registry_password_dek;
