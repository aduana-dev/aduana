-- +goose Up
-- What a cluster has and uses, as its agent last reported it (agent 0.9.0 and later):
-- node and pod counts, allocatable CPU and memory, what pods request, and what they use.
ALTER TABLE clusters ADD COLUMN usage jsonb, ADD COLUMN usage_at timestamptz;

-- +goose Down
ALTER TABLE clusters DROP COLUMN usage, DROP COLUMN usage_at;
