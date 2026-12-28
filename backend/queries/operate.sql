-- name: SetEnvironmentApproval :exec
UPDATE environments SET require_approval = $2, allow_self_approval = $3, approve_base_updates = $4, updated_at = now() WHERE id = $1;

-- name: CreateDeployRequest :one
INSERT INTO deploy_requests (environment_id, app_id, fingerprint, summary, requested_by, message, build_id) VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING *;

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

-- name: FillRevisionDelivery :exec
-- Only for a revision that says nothing about these settings yet: it records what applied
-- while it ran, and changes nothing the cluster sees.
UPDATE app_revisions SET spec = jsonb_set(spec, '{delivery}', @delivery::jsonb)
WHERE app_id = @app_id AND number = @number AND NOT spec ? 'delivery';

-- name: CopyRevision :exec
-- kept holds the parts of the spec a rollback leaves as they are now, such as
-- '{"volume": {...}, "delivery": {...}}'. A part that isn't in it is dropped.
INSERT INTO app_revisions (app_id, number, spec, secrets, resolved_image, created_by)
SELECT r.app_id, @new_number, (r.spec - 'volume' - 'delivery') || @kept::jsonb, r.secrets, r.resolved_image, @created_by FROM app_revisions r
WHERE r.app_id = @app_id AND r.number = @from_number;

