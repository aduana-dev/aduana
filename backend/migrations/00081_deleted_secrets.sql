-- +goose Up
-- A deleted secret keeps its values while a revision still pins them, since that revision
-- may be running or be rolled back to. Its name is free again at once.
ALTER TABLE secrets ADD COLUMN deleted_at timestamptz;
ALTER TABLE secrets DROP CONSTRAINT secrets_app_id_name_key;
CREATE UNIQUE INDEX secrets_app_id_name_key ON secrets (app_id, name) WHERE deleted_at IS NULL;

-- +goose Down
DELETE FROM secrets WHERE deleted_at IS NOT NULL;
DROP INDEX secrets_app_id_name_key;
ALTER TABLE secrets ADD CONSTRAINT secrets_app_id_name_key UNIQUE (app_id, name);
ALTER TABLE secrets DROP COLUMN deleted_at;
