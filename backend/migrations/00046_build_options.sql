-- +goose Up

-- Build options for repo apps: the build context (a folder of the repo, "." for its
-- root), the Dockerfile stage to build ("" for the last one), and build args people set,
-- as {"NAME": "value"}. The GIT_* and E_* build args are added by the platform.
ALTER TABLE repo_links
  ADD COLUMN build_context text NOT NULL DEFAULT '.',
  ADD COLUMN build_target text NOT NULL DEFAULT '',
  ADD COLUMN build_args jsonb NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE repo_links
  DROP COLUMN build_args,
  DROP COLUMN build_target,
  DROP COLUMN build_context;
