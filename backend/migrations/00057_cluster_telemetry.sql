-- +goose Up
-- Observability per cluster. telemetry holds the switch and each signal's sampling
-- ({} is off). The ingest token is derived from the master key and
-- telemetry_token_version, so raising the version rotates it. telemetry_at is when the
-- cluster last sent data.
ALTER TABLE clusters
  ADD COLUMN telemetry jsonb NOT NULL DEFAULT '{}',
  ADD COLUMN telemetry_token_version integer NOT NULL DEFAULT 1,
  ADD COLUMN telemetry_at timestamptz;

-- +goose Down
ALTER TABLE clusters DROP COLUMN telemetry, DROP COLUMN telemetry_token_version, DROP COLUMN telemetry_at;
