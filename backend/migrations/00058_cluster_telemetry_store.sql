-- +goose Up
-- Each cluster writes its telemetry straight to a ClickHouse of its own choosing, so the
-- platform no longer hands out an ingest token. The store's address, database and login
-- names live in clusters.telemetry; the two passwords are kept here, encrypted together.
-- telemetry_secrets_version rises with every change of them, so the pods that use them restart.
-- The platform no longer sees telemetry arrive either, so it can't say when the last did.
ALTER TABLE clusters
  DROP COLUMN telemetry_token_version,
  DROP COLUMN telemetry_at,
  ADD COLUMN telemetry_secrets_cipher bytea,
  ADD COLUMN telemetry_secrets_dek bytea,
  ADD COLUMN telemetry_secrets_version integer NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE clusters
  DROP COLUMN telemetry_secrets_cipher,
  DROP COLUMN telemetry_secrets_dek,
  DROP COLUMN telemetry_secrets_version,
  ADD COLUMN telemetry_token_version integer NOT NULL DEFAULT 1,
  ADD COLUMN telemetry_at timestamptz;
