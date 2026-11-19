-- +goose Up

-- A security gate per environment. With it on, an image that is new to an app must be
-- scanned before it deploys, and is refused when it has open vulnerabilities at or above
-- min_severity (block_vulnerabilities) or secrets left in its files (block_secrets). An
-- environment with no row uses the defaults: both on, blocking critical vulnerabilities.
CREATE TABLE environment_security_gates (
  environment_id        uuid PRIMARY KEY REFERENCES environments (id) ON DELETE CASCADE,
  block_vulnerabilities boolean NOT NULL DEFAULT true,
  min_severity          text NOT NULL DEFAULT 'critical' CHECK (min_severity IN ('critical', 'high', 'medium', 'low')),
  block_secrets         boolean NOT NULL DEFAULT true,
  updated_by            uuid REFERENCES users (id) ON DELETE SET NULL,
  updated_at            timestamptz NOT NULL DEFAULT now()
);

-- Scans also look for secrets in an image's files. What they find is a finding of kind
-- 'secret': package holds the file, installed the line. The secret itself is never stored.
ALTER TABLE findings
  DROP CONSTRAINT findings_kind_check,
  ADD CONSTRAINT findings_kind_check CHECK (kind IN ('vulnerability', 'secret'));

-- Whether an image's files were searched for secrets. A digest's files never change, so
-- once searched it stays searched; message says why a search couldn't run.
CREATE TABLE image_secret_scans (
  digest     text PRIMARY KEY,
  scanned    boolean NOT NULL,
  message    text NOT NULL DEFAULT '',
  scanned_at timestamptz NOT NULL DEFAULT now()
);

-- A repo build whose deploy waits for the gate: its own scan arrives after the build, so
-- the deploy is held until the scan is matched. waiting: held. passed: deployed or asked
-- for approval. blocked: refused, message says why. dropped: a newer build replaced it.
CREATE TABLE build_gates (
  build_id   uuid PRIMARY KEY REFERENCES builds (id) ON DELETE CASCADE,
  status     text NOT NULL CHECK (status IN ('waiting', 'passed', 'blocked', 'dropped')),
  message    text NOT NULL DEFAULT '',
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX build_gates_waiting ON build_gates (updated_at) WHERE status = 'waiting';

GRANT SELECT, INSERT, UPDATE, DELETE ON environment_security_gates, image_secret_scans, build_gates TO aduana_app;

-- +goose Down
DROP TABLE build_gates, image_secret_scans, environment_security_gates;
DELETE FROM findings WHERE kind = 'secret';
ALTER TABLE findings
  DROP CONSTRAINT findings_kind_check,
  ADD CONSTRAINT findings_kind_check CHECK (kind IN ('vulnerability'));
