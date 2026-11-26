-- +goose Up

-- A domain is defined once for the whole platform and attached to the clusters that
-- serve it. Before, each cluster kept its own list of names.
CREATE TABLE domains (
  id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name              text NOT NULL UNIQUE CHECK (name = lower(name)),
  -- Every project may use the domain, or only the ones in domain_projects.
  all_projects      boolean NOT NULL DEFAULT true,
  -- An endpoint under the domain serves traffic only once someone who manages domains
  -- has approved it.
  requires_approval boolean NOT NULL DEFAULT false,
  created_at        timestamptz NOT NULL DEFAULT now(),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  created_by        uuid REFERENCES users (id) ON DELETE SET NULL
);

CREATE TABLE domain_projects (
  domain_id  uuid NOT NULL REFERENCES domains (id) ON DELETE CASCADE,
  project_id uuid NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
  PRIMARY KEY (domain_id, project_id)
);

INSERT INTO domains (name) SELECT DISTINCT lower(domain) FROM cluster_domains;

ALTER TABLE cluster_domains ADD COLUMN domain_id uuid REFERENCES domains (id) ON DELETE CASCADE;
UPDATE cluster_domains cd SET domain_id = d.id FROM domains d WHERE d.name = lower(cd.domain);
ALTER TABLE cluster_domains ALTER COLUMN domain_id SET NOT NULL;
-- Dropping the column drops UNIQUE (cluster_id, domain) with it.
ALTER TABLE cluster_domains DROP COLUMN domain;
ALTER TABLE cluster_domains ADD CONSTRAINT cluster_domains_cluster_domain UNIQUE (cluster_id, domain_id);

-- One row per host and path an app claims under a domain, in its latest or its running
-- settings. It records who added the endpoint and when, and whether it may serve.
-- Endpoints under a domain that needs no approval are approved as they're added, with
-- nobody named in decided_by.
CREATE TABLE endpoints (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  app_id       uuid NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
  domain_id    uuid NOT NULL REFERENCES domains (id) ON DELETE CASCADE,
  host         text NOT NULL,
  path         text NOT NULL,
  status       text NOT NULL CHECK (status IN ('pending', 'approved', 'rejected')),
  requested_by uuid REFERENCES users (id) ON DELETE SET NULL,
  requested_at timestamptz NOT NULL DEFAULT now(),
  decided_by   uuid REFERENCES users (id) ON DELETE SET NULL,
  decided_at   timestamptz,
  reason       text NOT NULL DEFAULT '' CHECK (length(reason) <= 500),
  UNIQUE (app_id, host, path)
);
CREATE INDEX endpoints_domain ON endpoints (domain_id);
CREATE INDEX endpoints_open ON endpoints (requested_at) WHERE status = 'pending';

-- Endpoints that exist today, each credited to whoever saved the first revision that had
-- it. Revisions from before routes kept a list of hosts, each serving the whole app.
INSERT INTO endpoints (app_id, domain_id, host, path, status, requested_by, requested_at, decided_at)
SELECT DISTINCT ON (r.app_id, x.host, x.path)
       r.app_id, d.id, x.host, x.path, 'approved', r.created_by, r.created_at, r.created_at
FROM app_revisions r
JOIN apps a ON a.id = r.app_id
JOIN environments e ON e.id = a.environment_id
CROSS JOIN LATERAL (
  SELECT lower(t->>'host') AS host, COALESCE(NULLIF(t->>'path', ''), '/') AS path
  FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.spec->'routes') = 'array' THEN r.spec->'routes' ELSE '[]'::jsonb END) t
  UNION
  SELECT lower(h), '/'
  FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(r.spec->'publicUrls') = 'array' THEN r.spec->'publicUrls' ELSE '[]'::jsonb END) h
) x
JOIN cluster_domains cd ON cd.cluster_id = e.cluster_id
JOIN domains d ON d.id = cd.domain_id AND d.name = substr(x.host, strpos(x.host, '.') + 1)
WHERE EXISTS (
  SELECT 1 FROM app_revisions c
  WHERE c.app_id = a.id AND (c.number = a.latest_revision OR c.number = a.deployed_revision)
    AND (c.spec->'routes' @> jsonb_build_array(jsonb_build_object('host', x.host, 'path', x.path))
      OR (x.path = '/' AND c.spec->'publicUrls' @> to_jsonb(x.host)))
)
ORDER BY r.app_id, x.host, x.path, r.number;

GRANT SELECT, INSERT, UPDATE, DELETE ON domains, domain_projects, endpoints TO aduana_app;

-- Platform people manage domains.
UPDATE roles SET permissions = array_append(permissions, 'domain:manage')
WHERE name = 'platform' AND NOT 'domain:manage' = ANY (permissions);

-- +goose Down
UPDATE roles SET permissions = array_remove(permissions, 'domain:manage');
DROP TABLE endpoints;
ALTER TABLE cluster_domains ADD COLUMN domain text;
UPDATE cluster_domains cd SET domain = d.name FROM domains d WHERE d.id = cd.domain_id;
ALTER TABLE cluster_domains ALTER COLUMN domain SET NOT NULL;
ALTER TABLE cluster_domains DROP COLUMN domain_id;
ALTER TABLE cluster_domains ADD UNIQUE (cluster_id, domain);
DROP TABLE domain_projects;
DROP TABLE domains;
