-- name: SetEnvironmentApproval :exec
UPDATE environments SET require_approval = $2, allow_self_approval = $3, updated_at = now() WHERE id = $1;

-- name: CreateDeployRequest :one
INSERT INTO deploy_requests (environment_id, app_id, fingerprint, summary, requested_by, message) VALUES ($1, $2, $3, $4, $5, $6) RETURNING *;

-- name: GetDeployRequest :one
SELECT * FROM deploy_requests WHERE id = $1 AND environment_id = $2 FOR UPDATE;

-- name: DecideDeployRequest :exec
UPDATE deploy_requests SET status = $2, decided_by = $3, decided_at = now() WHERE id = $1;

-- name: ListDeployRequests :many
SELECT r.id, r.app_id, r.summary, r.status, r.created_at, r.requested_by, u.email AS requested_by_email
FROM deploy_requests r LEFT JOIN users u ON u.id = r.requested_by
WHERE r.environment_id = $1 AND r.status = 'pending' ORDER BY r.created_at;

-- name: HasPendingEnvironmentRequest :one
SELECT EXISTS (
  SELECT 1 FROM deploy_requests
  WHERE environment_id = $1 AND app_id IS NULL AND status = 'pending' AND fingerprint = $2
);

-- name: SetBundleApprover :exec
UPDATE deployments SET approved_by = $2 WHERE bundle_id = $1;

-- name: GetRevision :one
SELECT * FROM app_revisions WHERE app_id = $1 AND number = $2;

-- name: CopyRevision :exec
-- volume is '{}' for none or '{"volume": {...}}': a rollback keeps the volume that runs.
INSERT INTO app_revisions (app_id, number, spec, secrets, resolved_image, created_by)
SELECT r.app_id, @new_number, (r.spec - 'volume') || @volume::jsonb, r.secrets, r.resolved_image, @created_by FROM app_revisions r
WHERE r.app_id = @app_id AND r.number = @from_number;

-- name: CreateCustomDomain :one
INSERT INTO custom_domains (app_id, cluster_id, host, target) VALUES ($1, $2, $3, $4) RETURNING *;

-- name: ListAppDomains :many
SELECT * FROM custom_domains WHERE app_id = $1 ORDER BY host;

-- name: GetCustomDomain :one
SELECT * FROM custom_domains WHERE id = $1 AND app_id = $2 FOR UPDATE;

-- name: VerifyCustomDomain :exec
UPDATE custom_domains SET verified_at = now() WHERE id = $1;

-- name: DeleteCustomDomain :exec
DELETE FROM custom_domains WHERE id = $1;

-- name: ClusterVerifiedDomains :many
SELECT host FROM custom_domains WHERE cluster_id = $1 AND verified_at IS NOT NULL ORDER BY host;

-- name: EnvironmentVerifiedDomains :many
SELECT d.app_id, d.host FROM custom_domains d JOIN apps a ON a.id = d.app_id
WHERE a.environment_id = $1 AND d.verified_at IS NOT NULL ORDER BY d.host;

-- name: CountClusterDomains :one
SELECT count(*) FROM custom_domains WHERE cluster_id = $1;
