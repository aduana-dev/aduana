-- name: GetRollout :one
SELECT * FROM app_rollouts WHERE app_id = $1;

-- name: GetRolloutForUpdate :one
SELECT * FROM app_rollouts WHERE app_id = $1 FOR UPDATE;

-- name: EnvironmentRollouts :many
SELECT r.* FROM app_rollouts r JOIN apps a ON a.id = r.app_id WHERE a.environment_id = $1;

-- name: SaveRollout :exec
INSERT INTO app_rollouts (app_id, active_slot, live_revision, other_revision, phase, phase_since, scale_down_at, other_status, message)
VALUES (@app_id, @active_slot, @live_revision, sqlc.narg(other_revision), @phase, now(), sqlc.narg(scale_down_at), sqlc.narg(other_status), @message)
ON CONFLICT (app_id) DO UPDATE SET active_slot = EXCLUDED.active_slot, live_revision = EXCLUDED.live_revision,
  other_revision = EXCLUDED.other_revision, scale_down_at = EXCLUDED.scale_down_at,
  other_status = EXCLUDED.other_status, message = EXCLUDED.message,
  phase_since = CASE WHEN app_rollouts.phase = EXCLUDED.phase AND app_rollouts.other_revision IS NOT DISTINCT FROM EXCLUDED.other_revision
    THEN app_rollouts.phase_since ELSE now() END,
  phase = EXCLUDED.phase;

-- name: DeleteRollout :exec
DELETE FROM app_rollouts WHERE app_id = $1;

-- name: SetRolloutOtherStatus :execrows
-- Only the agent of the app's own cluster can report it.
UPDATE app_rollouts r SET other_status = @other_status::jsonb
FROM apps a JOIN environments e ON e.id = a.environment_id
WHERE r.app_id = @app_id AND a.id = r.app_id AND e.cluster_id = @cluster_id
  AND r.other_status IS DISTINCT FROM @other_status::jsonb;

-- name: ClearRolloutOtherStatus :exec
UPDATE app_rollouts SET other_status = NULL WHERE app_id = $1;

-- name: PendingRollouts :many
-- Rollouts the driver moves on: everything but an idle one.
SELECT r.app_id, a.environment_id, e.project_id
FROM app_rollouts r JOIN apps a ON a.id = r.app_id JOIN environments e ON e.id = a.environment_id
WHERE r.phase <> 'idle';

-- name: RevisionToRender :one
SELECT spec, secrets, resolved_image FROM app_revisions WHERE app_id = $1 AND number = $2;

-- name: RevisionAppliedAt :one
-- When the latest deploy of this revision reached the cluster. No rows if none has.
SELECT finished_at FROM deployments WHERE app_id = $1 AND app_revision = $2 AND status = 'applied'
ORDER BY finished_at DESC LIMIT 1;

-- name: GetWorkloadStatus :one
SELECT * FROM workload_status WHERE app_id = $1;

-- name: ReplaceWorkloadStatus :exec
-- Moves a status between the workload that serves and the other one, at a promotion.
UPDATE workload_status SET desired = @desired, ready = @ready, updated = @updated, restarts = @restarts,
  phase = @phase, reason = @reason, message = @message, instances = @instances::jsonb, revision = @revision, observed_at = now()
WHERE app_id = @app_id;

-- name: SetRevisionResolvedImage :exec
UPDATE app_revisions SET resolved_image = $3 WHERE app_id = $1 AND number = $2;
