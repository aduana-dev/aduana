-- +goose Up

-- Named destinations, such as nexus.local, that an admin keeps so developers can pick them
-- in network rules. NetworkPolicy works on IPs, so each one lists its CIDRs.
CREATE TABLE network_destinations (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name        text NOT NULL UNIQUE,
  description text NOT NULL DEFAULT '',
  cidrs       text[] NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  created_by  uuid REFERENCES users (id) ON DELETE SET NULL
);
GRANT SELECT, INSERT, UPDATE, DELETE ON network_destinations TO aduana_app;

INSERT INTO group_permissions (group_id, permission)
SELECT g.id, 'network:destinations' FROM groups g WHERE g.name IN ('Platform', 'Admin') AND g.is_system
ON CONFLICT DO NOTHING;

-- Links between apps now come from network policies. Each connection becomes an ingress
-- rule on its target, in the revisions it applied to: the latest for added and live
-- connections, the deployed one for live and removing ones. Revisions change in place so
-- the cluster keeps enforcing exactly what it did.
WITH wanted AS (
  SELECT c.to_app_id AS app_id, t.latest_revision AS number, f.name AS peer
  FROM connections c JOIN apps t ON t.id = c.to_app_id JOIN apps f ON f.id = c.from_app_id
  WHERE c.state IN ('added', 'live')
  UNION
  SELECT c.to_app_id, t.deployed_revision, f.name
  FROM connections c JOIN apps t ON t.id = c.to_app_id JOIN apps f ON f.id = c.from_app_id
  WHERE c.state IN ('live', 'removing') AND t.deployed_revision IS NOT NULL
), grouped AS (
  SELECT app_id, number, jsonb_agg(jsonb_build_object('kind', 'app', 'app', peer) ORDER BY peer) AS peers
  FROM wanted GROUP BY app_id, number
)
UPDATE app_revisions r
SET spec = jsonb_set(
  r.spec || jsonb_build_object('network', coalesce(r.spec->'network', '{}'::jsonb)),
  '{network,ingress}',
  coalesce(r.spec->'network'->'ingress', '[]'::jsonb) || jsonb_build_array(jsonb_build_object('peers', g.peers, 'ports', '[]'::jsonb)))
FROM grouped g
WHERE r.app_id = g.app_id AND r.number = g.number;

-- Callers that had restricted egress also allowed their connections out.
WITH wanted AS (
  SELECT c.from_app_id AS app_id, f.latest_revision AS number, t.name AS peer
  FROM connections c JOIN apps f ON f.id = c.from_app_id JOIN apps t ON t.id = c.to_app_id
  WHERE c.state IN ('added', 'live')
  UNION
  SELECT c.from_app_id, f.deployed_revision, t.name
  FROM connections c JOIN apps f ON f.id = c.from_app_id JOIN apps t ON t.id = c.to_app_id
  WHERE c.state IN ('live', 'removing') AND f.deployed_revision IS NOT NULL
), grouped AS (
  SELECT app_id, number, jsonb_agg(jsonb_build_object('kind', 'app', 'app', peer) ORDER BY peer) AS peers
  FROM wanted GROUP BY app_id, number
)
UPDATE app_revisions r
SET spec = jsonb_set(r.spec, '{network,egress}',
  coalesce(r.spec->'network'->'egress', '[]'::jsonb) || jsonb_build_array(jsonb_build_object('peers', g.peers, 'ports', '[]'::jsonb)))
FROM grouped g
WHERE r.app_id = g.app_id AND r.number = g.number
  AND (r.spec->'network'->>'restrictEgress' = 'true' OR r.spec->'network'->>'egressRestricted' = 'true');

DROP TABLE connections;

-- +goose Down
CREATE TABLE connections (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  environment_id uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
  from_app_id    uuid NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
  to_app_id      uuid NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
  state          text NOT NULL DEFAULT 'added' CHECK (state IN ('added', 'live', 'removing')),
  created_at     timestamptz NOT NULL DEFAULT now(),
  created_by     uuid REFERENCES users (id) ON DELETE SET NULL,
  UNIQUE (from_app_id, to_app_id),
  CHECK (from_app_id <> to_app_id)
);
CREATE INDEX connections_environment ON connections (environment_id);
GRANT SELECT, INSERT, UPDATE, DELETE ON connections TO aduana_app;
DELETE FROM group_permissions WHERE permission = 'network:destinations';
DROP TABLE network_destinations;
