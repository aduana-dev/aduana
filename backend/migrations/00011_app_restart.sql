-- +goose Up

-- When someone last asked for a rolling restart. It is stamped on the pod template, so a
-- new value restarts the pods and the same value keeps them as they are.
ALTER TABLE apps ADD COLUMN restarted_at timestamptz;

-- +goose Down
ALTER TABLE apps DROP COLUMN restarted_at;
