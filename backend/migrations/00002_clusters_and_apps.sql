-- +goose Up

CREATE TABLE clusters (
  id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name               text NOT NULL,
  role               text NOT NULL DEFAULT 'apps' CHECK (role IN ('apps', 'builds')),
  gateway_class      text NOT NULL,
  -- Where the Gateway's proxy pods run. It varies by controller, and NetworkPolicy needs it.
  gateway_namespace  text NOT NULL DEFAULT 'aduana-gateway',
  cluster_issuer     text NOT NULL,
  build_cluster_id   uuid REFERENCES clusters (id) ON DELETE SET NULL,
  agent_signing_key  bytea,  -- Ed25519 public key; proves who is connecting
  agent_sealing_key  bytea,  -- X25519 public key; secrets are sealed to it
  agent_version      text NOT NULL DEFAULT '',
  kubernetes_version text NOT NULL DEFAULT '',
  has_gateway_api    boolean NOT NULL DEFAULT false,
  has_cert_manager   boolean NOT NULL DEFAULT false,
  last_seen_at       timestamptz,
  created_at         timestamptz NOT NULL DEFAULT now(),
  updated_at         timestamptz NOT NULL DEFAULT now(),
  created_by         uuid REFERENCES users (id) ON DELETE SET NULL
);
CREATE UNIQUE INDEX clusters_name ON clusters (lower(name));

CREATE TABLE cluster_domains (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  cluster_id uuid NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
  domain     text NOT NULL,
  is_default boolean NOT NULL DEFAULT false,
  UNIQUE (cluster_id, domain)
);
CREATE UNIQUE INDEX cluster_domains_default ON cluster_domains (cluster_id) WHERE is_default;

CREATE TABLE enrollment_tokens (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  cluster_id uuid NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
  token_hash bytea NOT NULL UNIQUE,
  expires_at timestamptz NOT NULL,
  used_at    timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  created_by uuid REFERENCES users (id) ON DELETE SET NULL
);

CREATE TABLE environments (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  project_id uuid NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
  cluster_id uuid NOT NULL REFERENCES clusters (id) ON DELETE RESTRICT,
  name       text NOT NULL,
  namespace  text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  created_by uuid REFERENCES users (id) ON DELETE SET NULL,
  UNIQUE (project_id, name),
  UNIQUE (cluster_id, namespace)
);

CREATE TABLE apps (
  id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  environment_id      uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
  name                text NOT NULL,
  latest_revision     integer NOT NULL DEFAULT 1,
  deployed_revision   integer,  -- NULL until the first deploy
  created_at          timestamptz NOT NULL DEFAULT now(),
  updated_at          timestamptz NOT NULL DEFAULT now(),
  created_by          uuid REFERENCES users (id) ON DELETE SET NULL,
  UNIQUE (environment_id, name)
);

CREATE TABLE app_revisions (
  app_id         uuid NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
  number         integer NOT NULL,
  spec           jsonb NOT NULL,
  secrets        jsonb NOT NULL DEFAULT '[]',  -- Secret versions pinned by this revision
  resolved_image text,  -- Pinned by digest once the agent has resolved it
  created_at     timestamptz NOT NULL DEFAULT now(),
  created_by     uuid REFERENCES users (id) ON DELETE SET NULL,
  PRIMARY KEY (app_id, number)
);

CREATE TABLE secrets (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  app_id          uuid NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
  name            text NOT NULL,
  current_version integer NOT NULL DEFAULT 1,
  updated_at      timestamptz NOT NULL DEFAULT now(),
  updated_by      uuid REFERENCES users (id) ON DELETE SET NULL,
  UNIQUE (app_id, name)
);

CREATE TABLE secret_versions (
  secret_id   uuid NOT NULL REFERENCES secrets (id) ON DELETE CASCADE,
  version     integer NOT NULL,
  ciphertext  bytea NOT NULL,
  wrapped_dek bytea NOT NULL,
  kek_id      text NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (secret_id, version)
);

-- scope is 'cluster' or an Environment ID; each scope has its own revision line.
CREATE TABLE bundles (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  cluster_id     uuid NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
  scope          text NOT NULL,
  revision       bigint NOT NULL,
  digest         bytea NOT NULL,
  payload        bytea NOT NULL,
  signature      bytea NOT NULL,
  applied_at     timestamptz,
  apply_error    text,
  created_at     timestamptz NOT NULL DEFAULT now(),
  UNIQUE (cluster_id, scope, revision)
);

CREATE TABLE deployments (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  app_id          uuid NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
  app_revision    integer NOT NULL,
  bundle_id       uuid NOT NULL REFERENCES bundles (id) ON DELETE CASCADE,
  status          text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'applied', 'failed')),
  error           text NOT NULL DEFAULT '',
  triggered_by    uuid REFERENCES users (id) ON DELETE SET NULL,
  created_at      timestamptz NOT NULL DEFAULT now(),
  finished_at     timestamptz
);
CREATE INDEX deployments_app ON deployments (app_id, created_at DESC);
CREATE INDEX deployments_bundle ON deployments (bundle_id);

CREATE TABLE workload_status (
  app_id      uuid PRIMARY KEY REFERENCES apps (id) ON DELETE CASCADE,
  desired     integer NOT NULL,
  ready       integer NOT NULL,
  updated     integer NOT NULL,
  restarts    integer NOT NULL,
  phase       text NOT NULL,
  reason      text NOT NULL DEFAULT '',
  message     text NOT NULL DEFAULT '',
  observed_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE canvas_layouts (
  environment_id uuid PRIMARY KEY REFERENCES environments (id) ON DELETE CASCADE,
  positions      jsonb NOT NULL DEFAULT '{}',
  updated_at     timestamptz NOT NULL DEFAULT now()
);

GRANT SELECT, INSERT, UPDATE, DELETE ON
  clusters, cluster_domains, enrollment_tokens, environments, apps, app_revisions, secrets,
  secret_versions, bundles, deployments, workload_status, canvas_layouts TO aduana_app;

-- +goose Down
DROP TABLE canvas_layouts, workload_status, deployments, bundles, secret_versions, secrets,
  app_revisions, apps, environments, enrollment_tokens, cluster_domains, clusters;
