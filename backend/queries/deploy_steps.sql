-- What the Deploys tab shows about each deploy, step by step.

-- name: SetDeploymentGate :exec
UPDATE deployments SET gate = $2 WHERE id = $1;

-- name: UndeployedRuns :many
-- An app's recent runs that have no deployment: still building or waiting for approval,
-- or ended before anything deployed (the build failed, the gate refused it, nobody
-- approved it, or a newer build replaced it).
SELECT r.id, r.kind, r.status, r.error, r.started_at, r.finished_at, r.build_id, u.email AS triggered_by_email,
  COALESCE(b.commit_sha, '')::text AS commit_sha, COALESCE(b.commit_message, '')::text AS commit_message,
  COALESCE(b.status, '')::text AS build_status, COALESCE(b.kind = 'rebase', false)::boolean AS base_update, COALESCE(b.kind = 'rebuild', false)::boolean AS rebuild
FROM deploy_runs r
LEFT JOIN users u ON u.id = r.triggered_by
LEFT JOIN builds b ON b.id = r.build_id
WHERE r.app_id = $1 AND r.deployment_id IS NULL
ORDER BY r.started_at DESC LIMIT 20;

-- name: UnstartedBuilds :many
-- Builds of an app that haven't started a run yet: waiting for CI, or queued for a cluster.
SELECT b.id, b.status, b.message, b.created_at, u.email AS triggered_by_email, b.commit_sha, b.commit_message,
  (b.kind = 'rebase')::boolean AS base_update, (b.kind = 'rebuild')::boolean AS rebuild
FROM builds b LEFT JOIN users u ON u.id = b.triggered_by
WHERE b.app_id = $1 AND b.status IN ('waiting', 'queued')
  AND NOT EXISTS (SELECT 1 FROM deploy_runs r WHERE r.build_id = b.id)
ORDER BY b.created_at DESC;

-- name: GetAppRun :one
SELECT * FROM deploy_runs WHERE id = @id AND app_id = @app_id;

-- name: RunOfDeployment :one
SELECT * FROM deploy_runs WHERE app_id = @app_id AND deployment_id = @deployment_id ORDER BY started_at DESC LIMIT 1;

-- name: GetAppDeployment :one
SELECT d.id, d.app_revision, d.status, d.error, d.created_at, d.finished_at, d.gate,
  COALESCE(r.resolved_image, '')::text AS resolved_image
FROM deployments d
LEFT JOIN app_revisions r ON r.app_id = d.app_id AND r.number = d.app_revision
WHERE d.id = @id AND d.app_id = @app_id;

-- name: RunDeliveries :many
-- What each webhook was told about a run, and how sending it went. The URL, headers and
-- payload stay on the webhook's own page, which needs more than reading the app.
SELECT d.id, d.event, d.status, d.attempts, d.response_code, d.last_error, d.created_at, d.delivered_at, d.next_attempt_at,
  w.name AS webhook_name
FROM webhook_deliveries d JOIN project_webhooks w ON w.id = d.webhook_id
WHERE d.run_id = $1 ORDER BY d.created_at, w.name;

-- name: DeploymentApproval :one
-- The request an approval let through. Deciding it and deploying happen in one
-- transaction, so it was decided at the very moment the deployment was made.
SELECT q.status, q.summary, q.created_at, q.decided_at,
  COALESCE(ru.email, '')::text AS requested_by_email, COALESCE(du.email, '')::text AS decided_by_email
FROM deploy_requests q
LEFT JOIN users ru ON ru.id = q.requested_by
LEFT JOIN users du ON du.id = q.decided_by
WHERE q.environment_id = @environment_id AND (q.app_id = @app_id OR q.app_id IS NULL)
  AND q.status = 'approved' AND q.decided_at = @deployed_at
ORDER BY q.created_at DESC LIMIT 1;

-- name: RunApproval :one
-- The newest request to deploy an app made since a run started. A rebase's names it.
SELECT q.status, q.summary, q.created_at, q.decided_at,
  COALESCE(ru.email, '')::text AS requested_by_email, COALESCE(du.email, '')::text AS decided_by_email
FROM deploy_requests q
LEFT JOIN users ru ON ru.id = q.requested_by
LEFT JOIN users du ON du.id = q.decided_by
WHERE q.environment_id = @environment_id AND (q.app_id = @app_id OR q.app_id IS NULL) AND q.created_at >= @since
  AND q.build_id IS NOT DISTINCT FROM sqlc.narg(rebase_id)::uuid
ORDER BY q.created_at DESC LIMIT 1;

-- name: ImageScanCounts :one
-- The newest scan of an image, with its open findings counted.
SELECT s.status, s.message, s.created_at, s.finished_at,
  c.critical, c.high, c.medium, c.low, c.unknown, c.fixable, c.secrets
FROM scans s
CROSS JOIN LATERAL (
  SELECT count(*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'critical') AS critical,
    count(*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'high') AS high,
    count(*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'medium') AS medium,
    count(*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'low') AS low,
    count(*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'unknown') AS unknown,
    count(*) FILTER (WHERE f.kind = 'vulnerability' AND f.fixed <> '') AS fixable,
    count(*) FILTER (WHERE f.kind = 'secret') AS secrets
  FROM findings f WHERE f.subject = s.subject AND f.resolved_at IS NULL
) c
WHERE s.subject = $1
ORDER BY s.created_at DESC LIMIT 1;

-- name: GetBuildGate :one
SELECT build_id, status, message, updated_at FROM build_gates WHERE build_id = $1;
