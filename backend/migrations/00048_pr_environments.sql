-- +goose Up

-- PR environments. An environment with a rule gets a short-lived copy of itself for each
-- open, ready pull request against the rule's branch in a repo its apps build from. The
-- system creates and removes the copies; nobody creates them by hand.
CREATE TABLE pr_environment_rules (
  environment_id   uuid PRIMARY KEY REFERENCES environments (id) ON DELETE CASCADE,
  enabled          boolean NOT NULL DEFAULT false,
  -- PRs must target this branch. The base's apps that build from it are the ones a PR
  -- environment builds from the PR's branch.
  target_branch    text NOT NULL,
  max_environments integer NOT NULL DEFAULT 5 CHECK (max_environments BETWEEN 1 AND 50),
  comment_on_pr    boolean NOT NULL DEFAULT true,
  -- PRs by these logins get no environment, on top of the bots the Git server marks.
  ignored_authors  text[] NOT NULL DEFAULT '{}',
  next_check_at    timestamptz NOT NULL DEFAULT now(),
  last_checked_at  timestamptz,
  last_error       text NOT NULL DEFAULT '',
  updated_by       uuid REFERENCES users (id) ON DELETE SET NULL,
  updated_at       timestamptz NOT NULL DEFAULT now()
);

-- One row per pull request a rule has acted on. The row outlives its environment, so a
-- PR that is closed and reopened, or turned into a draft and back, keeps one comment.
--   active:    the PR has an environment.
--   skipped:   the PR should have one but doesn't, as reason says, such as the limit.
--   dismissed: someone deleted its environment. A new commit brings it back.
--   closed:    the PR no longer qualifies: merged, closed, a draft, or retargeted.
CREATE TABLE pr_environments (
  id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  base_environment_id uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
  environment_id      uuid UNIQUE REFERENCES environments (id) ON DELETE SET NULL,
  git_connection_id   uuid NOT NULL REFERENCES git_connections (id) ON DELETE CASCADE,
  repo                text NOT NULL,
  number              integer NOT NULL,
  title               text NOT NULL DEFAULT '',
  url                 text NOT NULL DEFAULT '',
  author              text NOT NULL DEFAULT '',
  head_branch         text NOT NULL,
  target_branch       text NOT NULL,
  head_sha            text NOT NULL DEFAULT '',
  status              text NOT NULL CHECK (status IN ('active', 'skipped', 'dismissed', 'closed')),
  reason              text NOT NULL DEFAULT '',
  -- Things people should know about the copy, such as a route that couldn't be kept.
  notes               text[] NOT NULL DEFAULT '{}',
  dismissed_sha       text NOT NULL DEFAULT '',
  comment_id          text NOT NULL DEFAULT '',
  comment_version     integer NOT NULL DEFAULT 0, -- Bitbucket needs it to edit a comment
  comment_hash        text NOT NULL DEFAULT '',
  comment_error       text NOT NULL DEFAULT '',
  created_at          timestamptz NOT NULL DEFAULT now(),
  updated_at          timestamptz NOT NULL DEFAULT now(),
  UNIQUE (base_environment_id, git_connection_id, repo, number)
);

GRANT SELECT, INSERT, UPDATE, DELETE ON pr_environment_rules, pr_environments TO aduana_app;

-- A repo app that doesn't follow its branch runs the build it was given and is never
-- polled. A PR environment's apps that the PR doesn't build run the base's build this way.
ALTER TABLE repo_links ADD COLUMN follow boolean NOT NULL DEFAULT true;

-- +goose Down
ALTER TABLE repo_links DROP COLUMN follow;
DROP TABLE pr_environments;
DROP TABLE pr_environment_rules;
