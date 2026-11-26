-- name: CreateDomain :one
INSERT INTO domains (name, all_projects, requires_approval, created_by) VALUES ($1, $2, $3, $4) RETURNING *;

-- name: EnsureDomain :one
-- The domain with this name, made open to every project when it's new.
INSERT INTO domains (name, created_by) VALUES ($1, $2)
ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name
RETURNING *;

-- name: GetDomainForUpdate :one
SELECT * FROM domains WHERE id = $1 FOR UPDATE;

-- name: ListDomains :many
SELECT * FROM domains ORDER BY name;

-- name: UpdateDomain :exec
UPDATE domains SET all_projects = $2, requires_approval = $3, updated_at = now() WHERE id = $1;

-- name: DeleteDomain :exec
DELETE FROM domains WHERE id = $1;

-- name: ListDomainProjects :many
SELECT dp.domain_id, p.id, p.name
FROM domain_projects dp JOIN projects p ON p.id = dp.project_id
ORDER BY lower(p.name);

-- name: ClearDomainProjects :exec
DELETE FROM domain_projects WHERE domain_id = $1;

-- name: AddDomainProjects :execrows
-- Unknown project IDs add nothing, so the count tells whether every one exists.
INSERT INTO domain_projects (domain_id, project_id)
SELECT @domain_id, p.id FROM projects p WHERE p.id = ANY (@project_ids::uuid[]);

-- name: ListProjectNames :many
-- Every project by name, for people who manage domains to choose from.
SELECT id, name FROM projects ORDER BY lower(name);

-- name: ListClusterNames :many
SELECT id, name FROM clusters ORDER BY lower(name);

-- name: EnvironmentDomains :many
-- The domains an environment's apps may use: the ones on its cluster that its project
-- is allowed.
SELECT d.id, d.name, cd.is_default, d.requires_approval
FROM cluster_domains cd JOIN domains d ON d.id = cd.domain_id
WHERE cd.cluster_id = @cluster_id
  AND (d.all_projects OR EXISTS (SELECT 1 FROM domain_projects dp WHERE dp.domain_id = d.id AND dp.project_id = @project_id))
ORDER BY cd.is_default DESC, d.name;

-- name: ClusterDomainFlags :many
-- Every domain on a cluster, with what decides who may use it.
SELECT d.id, d.name, d.all_projects, d.requires_approval
FROM cluster_domains cd JOIN domains d ON d.id = cd.domain_id
WHERE cd.cluster_id = $1;

-- name: ClustersServing :many
-- The clusters that serve any of these domains.
SELECT DISTINCT cd.cluster_id
FROM cluster_domains cd JOIN domains d ON d.id = cd.domain_id
WHERE d.name = ANY (@names::text[]);

-- name: RouteSpecs :many
-- Apps at each revision whose routes count: the latest, the running one, and during a
-- blue/green rollout the ones in its slots. For one app, one environment's apps, or all.
SELECT a.id AS app_id, a.name AS app_name, e.id AS environment_id, e.name AS environment_name,
       e.cluster_id, c.name AS cluster_name, p.id AS project_id, p.name AS project_name,
       (r.number = a.latest_revision)::boolean AS latest,
       (a.deployed_revision IS NOT NULL AND r.number = a.deployed_revision)::boolean AS deployed,
       r.spec
FROM apps a
JOIN environments e ON e.id = a.environment_id
JOIN projects p ON p.id = e.project_id
JOIN clusters c ON c.id = e.cluster_id
LEFT JOIN app_rollouts ro ON ro.app_id = a.id
JOIN app_revisions r ON r.app_id = a.id AND (
  r.number = a.latest_revision OR r.number = a.deployed_revision OR r.number = ro.live_revision
  OR (r.number = ro.other_revision AND ro.phase IN ('deploying', 'ready', 'failed')))
WHERE (sqlc.narg(app_id)::uuid IS NULL OR a.id = sqlc.narg(app_id)::uuid)
  AND (sqlc.narg(environment_id)::uuid IS NULL OR e.id = sqlc.narg(environment_id)::uuid)
ORDER BY a.id;

-- name: ListEndpoints :many
-- The endpoint rows of one app, one environment's apps, or every app.
SELECT en.* FROM endpoints en JOIN apps a ON a.id = en.app_id
WHERE (sqlc.narg(app_id)::uuid IS NULL OR a.id = sqlc.narg(app_id)::uuid)
  AND (sqlc.narg(environment_id)::uuid IS NULL OR a.environment_id = sqlc.narg(environment_id)::uuid);

-- name: InsertEndpoint :exec
INSERT INTO endpoints (app_id, domain_id, host, path, status, requested_by, decided_at)
VALUES (@app_id, @domain_id, @host, @path, @status, @requested_by, CASE WHEN @status::text = 'approved' THEN now() END)
ON CONFLICT (app_id, host, path) DO NOTHING;

-- name: DeleteEndpoint :exec
DELETE FROM endpoints WHERE id = $1;

-- name: GetEndpointForUpdate :one
SELECT * FROM endpoints WHERE id = $1 FOR UPDATE;

-- name: GetAppByID :one
SELECT * FROM apps WHERE id = $1;

-- name: GetDomain :one
SELECT * FROM domains WHERE id = $1;

-- name: DecideEndpoint :exec
UPDATE endpoints SET status = $2, decided_by = $3, decided_at = now(), reason = $4 WHERE id = $1;

-- name: ReleaseDomainEndpoints :many
-- A domain that stops needing approval lets every endpoint under it serve. Returns the
-- environments whose endpoints changed.
WITH released AS (
  UPDATE endpoints SET status = 'approved', decided_by = NULL, decided_at = now(), reason = ''
  WHERE domain_id = $1 AND status <> 'approved'
  RETURNING app_id
)
SELECT DISTINCT a.environment_id FROM released r JOIN apps a ON a.id = r.app_id;

-- name: ListEndpointRequests :many
-- Endpoints that someone has to decide on or did decide on, open ones first. Endpoints
-- approved without anyone, under domains that need no approval, are left out.
SELECT en.id, en.host, en.path, en.status, en.reason, en.requested_at, en.decided_at,
       d.id AS domain_id, d.name AS domain,
       a.id AS app_id, a.name AS app_name, e.id AS environment_id, e.name AS environment_name,
       p.id AS project_id, p.name AS project_name, c.name AS cluster_name,
       COALESCE(ru.display_name, '')::text AS requested_by_name, COALESCE(ru.email, '')::text AS requested_by_email,
       COALESCE(du.display_name, '')::text AS decided_by_name, COALESCE(du.email, '')::text AS decided_by_email
FROM endpoints en
JOIN domains d ON d.id = en.domain_id
JOIN apps a ON a.id = en.app_id
JOIN environments e ON e.id = a.environment_id
JOIN projects p ON p.id = e.project_id
JOIN clusters c ON c.id = e.cluster_id
LEFT JOIN users ru ON ru.id = en.requested_by
LEFT JOIN users du ON du.id = en.decided_by
WHERE en.status <> 'approved' OR en.decided_by IS NOT NULL
ORDER BY (en.status = 'pending') DESC, COALESCE(en.decided_at, en.requested_at) DESC
LIMIT 200;

-- name: CountOpenEndpoints :one
SELECT count(*) FROM endpoints WHERE status = 'pending';

-- name: DomainEndpointCounts :many
SELECT domain_id, count(*)::bigint AS endpoints, count(DISTINCT host)::bigint AS hostnames,
       count(*) FILTER (WHERE status = 'pending')::bigint AS pending
FROM endpoints GROUP BY domain_id;

-- name: DomainProjectsInUse :many
-- The projects with endpoints under a domain.
SELECT DISTINCT p.id, p.name
FROM endpoints en JOIN apps a ON a.id = en.app_id JOIN environments e ON e.id = a.environment_id
JOIN projects p ON p.id = e.project_id
WHERE en.domain_id = $1
ORDER BY p.name;

-- name: CountClusterDomainEndpoints :one
-- How many endpoints a cluster's apps have under a domain.
SELECT count(*) FROM endpoints en JOIN apps a ON a.id = en.app_id JOIN environments e ON e.id = a.environment_id
WHERE en.domain_id = @domain_id AND e.cluster_id = @cluster_id;

-- name: EndpointRecords :many
-- Who added each endpoint and when, and where its approval stands.
SELECT en.app_id, en.host, en.path, en.status, en.requested_at,
       COALESCE(u.display_name, '')::text AS requested_by_name, COALESCE(u.email, '')::text AS requested_by_email
FROM endpoints en LEFT JOIN users u ON u.id = en.requested_by;
