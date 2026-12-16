-- +goose Up

-- The security gate moves from the environment to each app, so switching it off for one
-- app leaves the others gated. An app with no row uses the defaults: both on, blocking
-- high or worse vulnerabilities. Critical alone is no longer a choice: high ones matter too.
CREATE TABLE app_security_gates (
  app_id                uuid PRIMARY KEY REFERENCES apps (id) ON DELETE CASCADE,
  block_vulnerabilities boolean NOT NULL DEFAULT true,
  min_severity          text NOT NULL DEFAULT 'high' CHECK (min_severity IN ('high', 'medium', 'low')),
  block_secrets         boolean NOT NULL DEFAULT true,
  updated_by            uuid REFERENCES users (id) ON DELETE SET NULL,
  updated_at            timestamptz NOT NULL DEFAULT now()
);

-- Each app keeps what its environment had, with critical raised to high.
INSERT INTO app_security_gates (app_id, block_vulnerabilities, min_severity, block_secrets, updated_by, updated_at)
SELECT a.id, g.block_vulnerabilities, CASE g.min_severity WHEN 'critical' THEN 'high' ELSE g.min_severity END,
  g.block_secrets, g.updated_by, g.updated_at
FROM apps a JOIN environment_security_gates g ON g.environment_id = a.environment_id;

DROP TABLE environment_security_gates;

-- A finding someone chose to ignore for an app until expires_at, with the reason. It covers
-- the finding in every image of the app: a vulnerability by rule and package, a secret by
-- rule and file (findings.package). The gate skips it while it's active: not ended and not
-- expired. ended_at is set when someone removes it or a new ignore replaces it, so every
-- reason stays on record.
CREATE TABLE app_finding_ignores (
  id         uuid PRIMARY KEY,
  app_id     uuid NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
  kind       text NOT NULL CHECK (kind IN ('vulnerability', 'secret')),
  rule_id    text NOT NULL,
  package    text NOT NULL,
  reason     text NOT NULL CHECK (length(trim(reason)) > 0),
  expires_at timestamptz NOT NULL,
  created_by uuid REFERENCES users (id) ON DELETE SET NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  ended_at   timestamptz,
  ended_by   uuid REFERENCES users (id) ON DELETE SET NULL
);
CREATE UNIQUE INDEX app_finding_ignores_current ON app_finding_ignores (app_id, kind, rule_id, package) WHERE ended_at IS NULL;
CREATE INDEX app_finding_ignores_app ON app_finding_ignores (app_id, created_at DESC);

GRANT SELECT, INSERT, UPDATE, DELETE ON app_security_gates, app_finding_ignores TO aduana_app;

-- +goose Down
DROP TABLE app_finding_ignores, app_security_gates;
CREATE TABLE environment_security_gates (
  environment_id        uuid PRIMARY KEY REFERENCES environments (id) ON DELETE CASCADE,
  block_vulnerabilities boolean NOT NULL DEFAULT true,
  min_severity          text NOT NULL DEFAULT 'critical' CHECK (min_severity IN ('critical', 'high', 'medium', 'low')),
  block_secrets         boolean NOT NULL DEFAULT true,
  updated_by            uuid REFERENCES users (id) ON DELETE SET NULL,
  updated_at            timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT, INSERT, UPDATE, DELETE ON environment_security_gates TO aduana_app;
