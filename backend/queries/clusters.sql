-- name: CreateCluster :one
INSERT INTO clusters (name, gateway_class, gateway_namespace, cluster_issuer, created_by) VALUES ($1, $2, $3, $4, $5) RETURNING *;

-- name: GetCluster :one
SELECT * FROM clusters WHERE id = $1;

-- name: GetClusterForUpdate :one
SELECT * FROM clusters WHERE id = $1 FOR UPDATE;

-- name: ListClusters :many
SELECT * FROM clusters ORDER BY lower(name);

-- name: DeleteCluster :exec
DELETE FROM clusters WHERE id = $1;

-- name: CountClusterEnvironments :one
SELECT count(*) FROM environments WHERE cluster_id = $1;

-- name: AddClusterDomain :execrows
INSERT INTO cluster_domains (cluster_id, domain_id, is_default) VALUES ($1, $2, $3)
ON CONFLICT (cluster_id, domain_id) DO NOTHING;

-- name: ListClusterDomains :many
SELECT cd.id, cd.cluster_id, cd.domain_id, d.name AS domain, cd.is_default
FROM cluster_domains cd JOIN domains d ON d.id = cd.domain_id
WHERE cd.cluster_id = $1 ORDER BY cd.is_default DESC, d.name;

-- name: ListAllClusterDomains :many
SELECT cd.id, cd.cluster_id, cd.domain_id, d.name AS domain, cd.is_default, c.name AS cluster_name
FROM cluster_domains cd JOIN domains d ON d.id = cd.domain_id JOIN clusters c ON c.id = cd.cluster_id
ORDER BY cd.is_default DESC, d.name, lower(c.name);

-- name: GetClusterDomain :one
SELECT * FROM cluster_domains WHERE id = $1 AND cluster_id = $2;

-- name: DeleteClusterDomain :execrows
DELETE FROM cluster_domains WHERE domain_id = $1 AND cluster_id = $2 AND NOT is_default;

-- name: CreateEnrollmentToken :one
INSERT INTO enrollment_tokens (cluster_id, token_hash, expires_at, created_by) VALUES ($1, $2, $3, $4) RETURNING *;

-- name: ClaimEnrollmentToken :one
UPDATE enrollment_tokens SET used_at = now()
WHERE token_hash = $1 AND used_at IS NULL AND expires_at > now()
RETURNING cluster_id;

-- name: ExpireEnrollmentTokens :exec
UPDATE enrollment_tokens SET expires_at = now() WHERE cluster_id = $1 AND used_at IS NULL;

-- name: SetAgentKeys :exec
UPDATE clusters SET agent_signing_key = $2, agent_sealing_key = $3, updated_at = now() WHERE id = $1;

-- name: ClearAgentKeys :exec
UPDATE clusters SET agent_signing_key = NULL, agent_sealing_key = NULL, last_seen_at = NULL, updated_at = now() WHERE id = $1;

-- name: RecordAgentHello :exec
UPDATE clusters SET agent_version = $2, kubernetes_version = $3, has_gateway_api = $4, has_cert_manager = $5,
  last_seen_at = now(), updated_at = now() WHERE id = $1;

-- name: TouchCluster :exec
UPDATE clusters SET last_seen_at = now() WHERE id = $1;

-- name: SetClusterGatewayClass :exec
UPDATE clusters SET gateway_class = $2, updated_at = now() WHERE id = $1;

-- name: SetClusterGatewayNamespace :exec
UPDATE clusters SET gateway_namespace = $2, updated_at = now() WHERE id = $1;

-- name: ListClusterEnvironments :many
SELECT * FROM environments WHERE cluster_id = $1 ORDER BY created_at FOR UPDATE;

-- name: ListAppClusters :many
SELECT id, name FROM clusters WHERE role = 'apps' ORDER BY lower(name);

-- name: ListProjectClusters :many
-- The clusters that run apps and the project's environments, and which environments.
SELECT c.id, c.name, c.all_environments, c.environments
FROM clusters c
WHERE c.role = 'apps'
  AND (c.all_projects OR EXISTS (SELECT 1 FROM cluster_projects cp WHERE cp.cluster_id = c.id AND cp.project_id = @project_id))
ORDER BY lower(c.name);

-- name: ClusterRunsProject :one
SELECT (c.all_projects OR EXISTS (SELECT 1 FROM cluster_projects cp WHERE cp.cluster_id = c.id AND cp.project_id = @project_id))::boolean
FROM clusters c WHERE c.id = @cluster_id;

-- name: ListClusterPlacements :many
-- Every environment on a cluster with its project, and the name the cluster's limits are
-- checked against: a PR environment's is its base environment's.
SELECT e.id, e.project_id, p.name AS project_name, e.name, COALESCE(b.name, e.name)::text AS base_name
FROM environments e
JOIN projects p ON p.id = e.project_id
LEFT JOIN pr_environments pr ON pr.environment_id = e.id
LEFT JOIN environments b ON b.id = pr.base_environment_id
WHERE e.cluster_id = $1
ORDER BY lower(p.name), e.name;

-- name: ListAllClusterProjects :many
SELECT cp.cluster_id, p.id, p.name
FROM cluster_projects cp JOIN projects p ON p.id = cp.project_id
ORDER BY lower(p.name);

-- name: ListClusterProjectIDs :many
SELECT project_id FROM cluster_projects WHERE cluster_id = $1;

-- name: ClearClusterProjects :exec
DELETE FROM cluster_projects WHERE cluster_id = $1;

-- name: AddClusterProjects :execrows
-- Unknown project IDs add nothing, so the count tells whether every one exists.
INSERT INTO cluster_projects (cluster_id, project_id)
SELECT @cluster_id, p.id FROM projects p WHERE p.id = ANY (@project_ids::uuid[]);

-- name: SetClusterAllProjects :exec
UPDATE clusters SET all_projects = $2, updated_at = now() WHERE id = $1;

-- name: ListEnvironmentNames :many
-- The names environments go by, PR environments left out, for limiting clusters by name.
SELECT DISTINCT e.name FROM environments e
WHERE NOT EXISTS (SELECT 1 FROM pr_environments pr WHERE pr.environment_id = e.id)
ORDER BY e.name;

-- name: SetClusterUsage :exec
UPDATE clusters SET usage = $2, usage_at = now() WHERE id = $1;

-- name: ClusterVolumeTotals :many
-- Volume space across each cluster's apps, from the last status each reported.
SELECT e.cluster_id,
       COALESCE(SUM((v->>'usedBytes')::bigint), 0)::bigint AS used_bytes,
       COALESCE(SUM((v->>'capacityBytes')::bigint), 0)::bigint AS capacity_bytes
FROM workload_status s
JOIN apps a ON a.id = s.app_id
JOIN environments e ON e.id = a.environment_id
CROSS JOIN LATERAL jsonb_array_elements(s.volumes) v
GROUP BY e.cluster_id;

-- name: SetClusterEnvironments :exec
UPDATE clusters SET all_environments = $2, environments = @environments::text[], updated_at = now() WHERE id = $1;

-- name: SetClusterTelemetry :exec
UPDATE clusters SET telemetry = $2, updated_at = now() WHERE id = $1;

-- name: SetClusterTelemetrySecrets :exec
UPDATE clusters SET telemetry_secrets_cipher = $2, telemetry_secrets_dek = $3,
  telemetry_secrets_version = telemetry_secrets_version + 1, updated_at = now() WHERE id = $1;

-- name: SetClusterGatewayStatus :exec
UPDATE clusters SET gateway_status = $2, gateway_status_at = now() WHERE id = $1;

-- name: SetClusterTelemetryStatus :exec
UPDATE clusters SET telemetry_status = $2, telemetry_status_at = now() WHERE id = $1;

-- name: ClusterBundleStates :many
-- The latest cluster-wide bundle of each cluster, and whether its agent applied it.
SELECT DISTINCT ON (cluster_id) cluster_id, revision, created_at, applied_at, apply_error
FROM bundles WHERE scope = 'cluster' ORDER BY cluster_id, revision DESC;
