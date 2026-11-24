-- +goose Up

-- How full each instance's volume was over time, for the volume's usage chart. A row is
-- written when usage changes; the chart holds each value until the next one. Kept 7 days.
CREATE TABLE volume_usage (
  app_id         uuid NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
  instance       text NOT NULL,
  at             timestamptz NOT NULL DEFAULT now(),
  used_bytes     bigint NOT NULL,
  capacity_bytes bigint NOT NULL
);
CREATE INDEX volume_usage_app ON volume_usage (app_id, at);
GRANT SELECT, INSERT, DELETE ON volume_usage TO aduana_app;

-- +goose Down
DROP TABLE volume_usage;
