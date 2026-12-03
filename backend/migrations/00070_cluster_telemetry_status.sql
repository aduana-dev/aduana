-- +goose Up
-- The telemetry DaemonSet's state as the cluster's agent last reported it: whether it
-- exists, how many of its pods are ready and current, and what's wrong with the rest.
ALTER TABLE clusters ADD COLUMN telemetry_status jsonb, ADD COLUMN telemetry_status_at timestamptz;

-- +goose Down
ALTER TABLE clusters DROP COLUMN telemetry_status, DROP COLUMN telemetry_status_at;
