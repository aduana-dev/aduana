-- +goose Up

-- An optional note from the person who deployed, like a commit message.
ALTER TABLE deployments ADD COLUMN message text NOT NULL DEFAULT '';
ALTER TABLE deploy_requests ADD COLUMN message text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE deploy_requests DROP COLUMN message;
ALTER TABLE deployments DROP COLUMN message;
