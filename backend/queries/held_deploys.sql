-- name: CreateHeldDeploy :one
INSERT INTO held_deploys (environment_id, app_id, apps, fingerprint, message, requested_by, automatic)
VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING *;

-- name: ReplaceHeldDeploys :exec
-- A newer deploy of any of the same apps takes over: earlier ones have nothing left to say.
DELETE FROM held_deploys h WHERE h.environment_id = @environment_id
  AND EXISTS (SELECT 1 FROM jsonb_object_keys(h.apps) k WHERE k = ANY(@app_ids::text[]));

-- name: WaitingHeldDeploys :many
SELECT id, environment_id FROM held_deploys WHERE status = 'waiting' ORDER BY created_at;

-- name: GetHeldDeployForUpdate :one
SELECT * FROM held_deploys WHERE id = $1 AND environment_id = $2 FOR UPDATE;

-- name: EndHeldDeploy :exec
UPDATE held_deploys SET status = $2, reason = $3, ended_at = now() WHERE id = $1 AND status = 'waiting';

-- name: EnvironmentHeldDeploys :many
-- The deploys that wait, and the ones that didn't go out. Callers leave out those whose apps
-- moved on since.
SELECT h.*, u.email AS requested_by_email
FROM held_deploys h LEFT JOIN users u ON u.id = h.requested_by
WHERE h.environment_id = $1 AND h.status IN ('waiting', 'blocked', 'failed')
ORDER BY h.created_at;

-- name: AutoDeployHeld :one
-- Whether the revision of an app that isn't deployed is auto-deploy's own: a tag that waits
-- for its scan, or that the gate refused. A newer tag then replaces it.
SELECT EXISTS (
  SELECT 1 FROM held_deploys h WHERE h.app_id = @app_id::uuid AND h.automatic AND h.status IN ('waiting', 'blocked')
    AND (h.apps ->> (@app_id::uuid)::text)::int = @revision::int
)::boolean AS held;
