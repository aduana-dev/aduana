-- +goose Up

CREATE TABLE git_connections (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name          text NOT NULL UNIQUE,
  provider      text NOT NULL CHECK (provider IN ('bitbucket_dc', 'github')),
  base_url      text NOT NULL,
  token_cipher  bytea NOT NULL,
  token_dek     bytea NOT NULL,
  webhook_cipher bytea NOT NULL,
  webhook_dek   bytea NOT NULL,
  poll_seconds  integer NOT NULL DEFAULT 300,
  created_at    timestamptz NOT NULL DEFAULT now(),
  created_by    uuid REFERENCES users (id) ON DELETE SET NULL
);

CREATE TABLE registries (
  cluster_id    uuid PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
  host          text NOT NULL,
  username      text NOT NULL,
  password_cipher bytea NOT NULL,
  password_dek  bytea NOT NULL,
  insecure      boolean NOT NULL DEFAULT false,
  updated_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE repo_links (
  app_id            uuid PRIMARY KEY REFERENCES apps (id) ON DELETE CASCADE,
  git_connection_id uuid NOT NULL REFERENCES git_connections (id) ON DELETE RESTRICT,
  repo              text NOT NULL,
  branch            text NOT NULL,
  dockerfile_path   text NOT NULL,
  last_seen_commit  text,
  last_polled_at    timestamptz
);

CREATE TABLE builds (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  app_id        uuid NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
  cluster_id    uuid NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,  -- Where it runs
  commit_sha    text NOT NULL,
  status        text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'dispatched', 'running', 'succeeded', 'failed')),
  image         text NOT NULL,
  image_digest  text NOT NULL DEFAULT '',
  log           text NOT NULL DEFAULT '',
  message       text NOT NULL DEFAULT '',
  triggered_by  uuid REFERENCES users (id) ON DELETE SET NULL,
  created_at    timestamptz NOT NULL DEFAULT now(),
  dispatched_at timestamptz,
  finished_at   timestamptz
);
CREATE INDEX builds_app ON builds (app_id, created_at DESC);
CREATE INDEX builds_open ON builds (status) WHERE status IN ('queued', 'dispatched', 'running');

GRANT SELECT, INSERT, UPDATE, DELETE ON git_connections, registries, repo_links, builds TO aduana_app;

-- +goose Down
DROP TABLE builds, repo_links, registries, git_connections;
