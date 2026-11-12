-- +goose Up

-- What an app's pods use right now, summed, as metrics-server reports it. NULL when the
-- cluster has no metrics-server. The request and limit give the usage a scale.
ALTER TABLE workload_status
  ADD COLUMN cpu_millicores bigint,
  ADD COLUMN memory_bytes bigint,
  ADD COLUMN cpu_request_millicores bigint NOT NULL DEFAULT 0,
  ADD COLUMN memory_limit_bytes bigint NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE workload_status
  DROP COLUMN cpu_millicores, DROP COLUMN memory_bytes,
  DROP COLUMN cpu_request_millicores, DROP COLUMN memory_limit_bytes;
