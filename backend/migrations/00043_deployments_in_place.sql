-- +goose Up
-- A deploy that leaves every pod of its app as it was, such as a route, network or config
-- file content change. It is applied without a rollout, so the app never shows as deploying.
ALTER TABLE deployments ADD COLUMN in_place boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE deployments DROP COLUMN in_place;
