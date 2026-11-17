-- +goose Up

-- Security scanning, phase 1. An image built from a repo is scanned once by its build Job
-- into a CycloneDX SBOM, and the backend matches the SBOM against Trivy's vulnerability
-- database. Findings belong to the image digest, not to an app.
CREATE TABLE scans (
  id            uuid PRIMARY KEY,
  kind          text NOT NULL CHECK (kind IN ('image')),
  subject       text NOT NULL, -- The image digest, sha256:...
  build_id      uuid REFERENCES builds (id) ON DELETE CASCADE,
  cluster_id    uuid REFERENCES clusters (id) ON DELETE SET NULL, -- Where the scan ran
  -- pending: the SBOM is stored and waits to be matched. matching: the backend is matching it.
  status        text NOT NULL CHECK (status IN ('pending', 'matching', 'succeeded', 'failed')),
  message       text NOT NULL DEFAULT '', -- Why it failed, in plain words
  trivy_version text NOT NULL DEFAULT '', -- The backend's Trivy that matched it
  created_at    timestamptz NOT NULL DEFAULT now(),
  claimed_at    timestamptz,
  finished_at   timestamptz
);
CREATE INDEX scans_build ON scans (build_id);
CREATE INDEX scans_open ON scans (status) WHERE status IN ('pending', 'matching');

-- The latest SBOM of each image digest.
CREATE TABLE sboms (
  digest        text PRIMARY KEY,
  scan_id       uuid REFERENCES scans (id) ON DELETE SET NULL,
  sbom          bytea NOT NULL, -- Gzipped CycloneDX JSON
  package_count integer NOT NULL,
  created_at    timestamptz NOT NULL DEFAULT now()
);

-- One row per vulnerability per installed package. resolved_at is set when a later match
-- no longer finds it.
CREATE TABLE findings (
  subject     text NOT NULL,
  kind        text NOT NULL CHECK (kind IN ('vulnerability')),
  rule_id     text NOT NULL, -- CVE or advisory ID
  package     text NOT NULL,
  installed   text NOT NULL,
  fixed       text NOT NULL DEFAULT '', -- Empty when no fix exists
  severity    text NOT NULL CHECK (severity IN ('critical', 'high', 'medium', 'low', 'unknown')),
  title       text NOT NULL DEFAULT '',
  location    text NOT NULL DEFAULT '',
  url         text NOT NULL DEFAULT '',
  first_seen  timestamptz NOT NULL DEFAULT now(),
  resolved_at timestamptz,
  PRIMARY KEY (subject, kind, rule_id, package, installed)
);

GRANT SELECT, INSERT, UPDATE, DELETE ON scans, sboms, findings TO aduana_app;

-- +goose Down
DROP TABLE findings, sboms, scans;
