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

-- name: AddClusterDomain :one
INSERT INTO cluster_domains (cluster_id, domain, is_default) VALUES ($1, $2, $3) RETURNING *;

-- name: ListClusterDomains :many
SELECT * FROM cluster_domains WHERE cluster_id = $1 ORDER BY is_default DESC, domain;

-- name: ListAllClusterDomains :many
SELECT * FROM cluster_domains ORDER BY is_default DESC, domain;

-- name: DeleteClusterDomain :execrows
DELETE FROM cluster_domains WHERE id = $1 AND cluster_id = $2 AND NOT is_default;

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
