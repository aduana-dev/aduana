-- +goose Up

-- Access set for one environment, for a team or for one person. It replaces, in that
-- environment, what they'd otherwise hold there: a team's entry stands in for each
-- member's own permissions from that team, and a person's entry stands in for everything
-- their teams give them. An empty list takes the environment away. A team that doesn't
-- work on the project reaches just the environments that name it.
CREATE TABLE environment_access (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  environment_id uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
  team_id        uuid REFERENCES teams (id) ON DELETE CASCADE,
  user_id        uuid REFERENCES users (id) ON DELETE CASCADE,
  -- Environment-scoped project permissions only.
  permissions    text[] NOT NULL DEFAULT '{}',
  created_by     uuid REFERENCES users (id) ON DELETE SET NULL,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  CHECK ((team_id IS NULL) <> (user_id IS NULL))
);
CREATE UNIQUE INDEX environment_access_team ON environment_access (environment_id, team_id) WHERE team_id IS NOT NULL;
CREATE UNIQUE INDEX environment_access_user ON environment_access (environment_id, user_id) WHERE user_id IS NOT NULL;
CREATE INDEX environment_access_team_id ON environment_access (team_id) WHERE team_id IS NOT NULL;
CREATE INDEX environment_access_user_id ON environment_access (user_id) WHERE user_id IS NOT NULL;
GRANT SELECT, INSERT, UPDATE, DELETE ON environment_access TO aduana_app;

-- Webhooks belong to one environment now, so managing them is an environment permission.
UPDATE team_member_permissions SET permission = 'environment:webhooks' WHERE permission = 'project:webhooks';
UPDATE teams SET default_permissions = array_replace(default_permissions, 'project:webhooks', 'environment:webhooks')
WHERE 'project:webhooks' = ANY (default_permissions);

-- Each webhook belongs to one environment. One that heard about several, or about every
-- environment, becomes a copy per environment. A copy keeps its original's signing secret
-- and headers, which were sealed with the original's ID: seal_id names the ID they were
-- sealed with. A webhook for a PR environment moves to its base, whose webhooks now hear
-- about its PR environments. One that named no environment still there is removed: it
-- could no longer fire.
ALTER TABLE project_webhooks
  ADD COLUMN environment_id uuid REFERENCES environments (id) ON DELETE CASCADE,
  ADD COLUMN seal_id uuid;
UPDATE project_webhooks SET seal_id = id;

CREATE TEMP TABLE webhook_split ON COMMIT DROP AS
SELECT s.webhook_id, s.environment_id, row_number() OVER (PARTITION BY s.webhook_id ORDER BY e.created_at, e.id) AS n
FROM (
  SELECT DISTINCT w.id AS webhook_id, COALESCE(pr.base_environment_id, e.id) AS environment_id
  FROM project_webhooks w
  JOIN environments e ON e.project_id = w.project_id
  LEFT JOIN pr_environments pr ON pr.environment_id = e.id
  WHERE (w.environment_ids IS NULL AND pr.id IS NULL) OR e.id = ANY (w.environment_ids)
) s
JOIN environments e ON e.id = s.environment_id;

UPDATE project_webhooks w SET environment_id = s.environment_id
FROM webhook_split s WHERE s.webhook_id = w.id AND s.n = 1;

INSERT INTO project_webhooks (id, project_id, environment_id, seal_id, name, url, method, query_params, body_template,
  headers_cipher, headers_dek, secret_cipher, secret_dek, events, enabled, created_by, created_at, updated_at)
SELECT gen_random_uuid(), w.project_id, s.environment_id, w.seal_id, w.name, w.url, w.method, w.query_params, w.body_template,
  w.headers_cipher, w.headers_dek, w.secret_cipher, w.secret_dek, w.events, w.enabled, w.created_by, w.created_at, w.updated_at
FROM webhook_split s JOIN project_webhooks w ON w.id = s.webhook_id
WHERE s.n > 1;

DELETE FROM project_webhooks WHERE environment_id IS NULL;

ALTER TABLE project_webhooks
  ALTER COLUMN environment_id SET NOT NULL,
  ALTER COLUMN seal_id SET NOT NULL,
  DROP COLUMN environment_ids;
CREATE INDEX project_webhooks_environment ON project_webhooks (environment_id);

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN
  RAISE EXCEPTION 'going back would merge per-environment webhooks and lose environment access';
END $$;
-- +goose StatementEnd
