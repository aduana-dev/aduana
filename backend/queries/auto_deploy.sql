-- name: GetAutoDeploy :one
SELECT * FROM app_auto_deploy WHERE app_id = $1;

-- name: EnvironmentAutoDeploys :many
SELECT d.* FROM app_auto_deploy d JOIN apps a ON a.id = d.app_id WHERE a.environment_id = $1;

-- name: UpsertAutoDeploy :exec
-- Saving checks again on the next tick.
INSERT INTO app_auto_deploy (app_id, policy, semver_level, prerelease, tag_filter, deploy_now, updated_by)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (app_id) DO UPDATE SET policy = EXCLUDED.policy, semver_level = EXCLUDED.semver_level,
  prerelease = EXCLUDED.prerelease, tag_filter = EXCLUDED.tag_filter, deploy_now = EXCLUDED.deploy_now,
  updated_by = EXCLUDED.updated_by, updated_at = now(), last_checked_at = NULL, last_error = NULL;

-- name: DeleteAutoDeploy :exec
DELETE FROM app_auto_deploy WHERE app_id = $1;

-- name: DueAutoDeploys :many
-- Apps waiting for their first deploy, and repo apps, are left alone.
SELECT d.*, a.environment_id FROM app_auto_deploy d JOIN apps a ON a.id = d.app_id
WHERE a.deployed_revision IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM repo_links l WHERE l.app_id = d.app_id)
  AND (d.last_checked_at IS NULL OR d.last_checked_at < now() - make_interval(secs => @interval_seconds::int))
ORDER BY d.last_checked_at NULLS FIRST;

-- name: MarkAutoDeployChecked :exec
UPDATE app_auto_deploy SET last_checked_at = now() WHERE app_id = $1;

-- name: SetAutoDeployError :exec
UPDATE app_auto_deploy SET last_error = $2 WHERE app_id = $1;

-- name: SetOfferedTag :exec
UPDATE app_auto_deploy SET last_offered_tag = $2 WHERE app_id = $1;

-- name: CopyAutoDeploy :exec
INSERT INTO app_auto_deploy (app_id, policy, semver_level, prerelease, tag_filter, deploy_now, updated_by)
SELECT @to_app_id::uuid, src.policy, src.semver_level, src.prerelease, src.tag_filter,
  src.deploy_now AND @allow_deploy_now::boolean, sqlc.narg(updated_by)::uuid
FROM app_auto_deploy src WHERE src.app_id = @from_app_id::uuid;

-- name: RestoreAutoDeploy :exec
INSERT INTO app_auto_deploy SELECT (r.v).* FROM (SELECT jsonb_populate_recordset(NULL::app_auto_deploy, @rows::jsonb) AS v) r;
