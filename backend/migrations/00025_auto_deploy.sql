-- +goose Up

-- Apps that run an image can follow its newer tags. The policy saves at once, without a
-- revision, and the watcher keeps its state beside it. Repo apps never have a row: they
-- deploy on every push already.
CREATE TABLE app_auto_deploy (
  app_id           uuid PRIMARY KEY REFERENCES apps (id) ON DELETE CASCADE,
  policy           text NOT NULL CHECK (policy IN ('semver', 'alphabetical', 'numeric')),
  semver_level     text NOT NULL DEFAULT 'minor' CHECK (semver_level IN ('patch', 'minor', 'major')),
  prerelease       text NOT NULL DEFAULT '', -- Glob on the pre-release part; empty means stable releases only
  tag_filter       text NOT NULL DEFAULT '', -- RE2; its first capture group, if any, is what's compared
  deploy_now       boolean NOT NULL DEFAULT false,
  last_checked_at  timestamptz,
  last_offered_tag text, -- So a discarded change isn't offered again on the next check
  last_error       text,
  updated_by       uuid REFERENCES users (id) ON DELETE SET NULL,
  updated_at       timestamptz NOT NULL DEFAULT now()
);

GRANT SELECT, INSERT, UPDATE, DELETE ON app_auto_deploy TO aduana_app;

-- +goose Down
DROP TABLE app_auto_deploy;
