-- name: CreateWebhook :exec
INSERT INTO project_webhooks (id, project_id, environment_id, seal_id, name, url, method, query_params, body_template, headers_cipher, headers_dek,
  secret_cipher, secret_dek, events, enabled, created_by)
VALUES (@id, @project_id, @environment_id, @id, @name, @url, @method, @query_params::jsonb, @body_template, sqlc.narg(headers_cipher)::bytea, sqlc.narg(headers_dek)::bytea,
  @secret_cipher, @secret_dek, @events::text[], @enabled, @created_by);

-- name: ListWebhooks :many
-- An environment's webhooks. The secret never leaves the database this way.
SELECT w.id, w.seal_id, w.name, w.url, w.method, w.query_params, w.body_template, w.headers_cipher, w.headers_dek, w.events, w.enabled, w.created_at, w.updated_at,
  COALESCE(d.status, '')::text AS last_status
FROM project_webhooks w
LEFT JOIN LATERAL (SELECT status FROM webhook_deliveries WHERE webhook_id = w.id ORDER BY created_at DESC LIMIT 1) d ON true
WHERE w.environment_id = $1 ORDER BY w.created_at;

-- name: GetWebhook :one
SELECT * FROM project_webhooks WHERE id = @id AND environment_id = @environment_id;

-- name: UpdateWebhook :execrows
UPDATE project_webhooks SET name = @name, url = @url, method = @method, query_params = @query_params::jsonb, body_template = @body_template,
  headers_cipher = sqlc.narg(headers_cipher)::bytea, headers_dek = sqlc.narg(headers_dek)::bytea, events = @events::text[],
  enabled = @enabled, updated_at = now()
WHERE id = @id AND environment_id = @environment_id;

-- name: SetWebhookSecret :execrows
UPDATE project_webhooks SET secret_cipher = @secret_cipher, secret_dek = @secret_dek, updated_at = now()
WHERE id = @id AND environment_id = @environment_id;

-- name: DeleteWebhook :execrows
DELETE FROM project_webhooks WHERE id = @id AND environment_id = @environment_id;

-- name: EnqueueDeliveries :execrows
-- Queues an event for every enabled webhook of the environment that wants it. A PR
-- environment's deploys go to its base environment's webhooks.
INSERT INTO webhook_deliveries (webhook_id, run_id, event, payload)
SELECT w.id, @run_id, @event::text, @payload::jsonb FROM project_webhooks w
WHERE w.enabled AND @event::text = ANY (w.events)
  AND w.environment_id IN (
    SELECT @environment_id::uuid
    UNION ALL
    SELECT base_environment_id FROM pr_environments WHERE environment_id = @environment_id::uuid);

-- name: EnqueueDelivery :one
INSERT INTO webhook_deliveries (webhook_id, run_id, event, payload)
VALUES (@webhook_id, sqlc.narg(run_id)::uuid, @event, @payload::jsonb) RETURNING id;

-- name: ClaimDueDeliveries :many
-- Leases due deliveries for a while, so a crash mid-send retries them. A delivery waits
-- while an earlier one about the same run to the same webhook is pending, so post_deploy
-- never arrives before pre_deploy.
UPDATE webhook_deliveries d SET attempts = d.attempts + 1, next_attempt_at = now() + interval '2 minutes'
FROM project_webhooks w
WHERE w.id = d.webhook_id AND d.id IN (
  SELECT x.id FROM webhook_deliveries x
  WHERE x.status = 'pending' AND x.next_attempt_at <= now()
    AND NOT EXISTS (
      SELECT 1 FROM webhook_deliveries y
      WHERE y.webhook_id = x.webhook_id AND y.run_id = x.run_id AND y.status = 'pending' AND y.created_at < x.created_at)
  ORDER BY x.created_at LIMIT @max_rows FOR UPDATE SKIP LOCKED)
RETURNING d.id, d.webhook_id, d.event, d.payload, d.attempts, w.seal_id, w.url, w.method, w.query_params, w.body_template,
  w.headers_cipher, w.headers_dek, w.secret_cipher, w.secret_dek;

-- name: FinishDelivery :exec
UPDATE webhook_deliveries SET status = @status, response_code = sqlc.narg(response_code)::integer, last_error = @last_error,
  next_attempt_at = @next_attempt_at, delivered_at = CASE WHEN @status = 'delivered' THEN now() END
WHERE id = @id;

-- name: ListDeliveries :many
SELECT id, run_id, event, payload, status, attempts, response_code, last_error, created_at, delivered_at, next_attempt_at
FROM webhook_deliveries WHERE webhook_id = $1 ORDER BY created_at DESC LIMIT 50;

-- name: GetDelivery :one
SELECT * FROM webhook_deliveries WHERE id = @id AND webhook_id = @webhook_id;

-- name: DeployingRun :one
SELECT * FROM deploy_runs WHERE app_id = $1 AND status = 'deploying' FOR UPDATE;

-- name: BuildingRun :one
SELECT * FROM deploy_runs WHERE build_id = $1 AND status = 'building' FOR UPDATE;

-- name: BuildRun :one
-- The open run of a build that hasn't deployed yet.
SELECT * FROM deploy_runs WHERE build_id = $1 AND status IN ('building', 'awaiting_approval') FOR UPDATE;

-- name: AwaitingRuns :many
-- An app's runs waiting for approval. Those of rebases and rebuilds are apart: each is asked for and
-- approved on its own, beside a request for the app's settings.
SELECT r.* FROM deploy_runs r WHERE r.app_id = @app_id AND r.status = 'awaiting_approval'
  AND EXISTS (SELECT 1 FROM builds b WHERE b.id = r.build_id AND b.kind <> 'build') = @rebase::boolean
ORDER BY r.started_at DESC FOR UPDATE;

-- name: CreateRun :one
INSERT INTO deploy_runs (project_id, environment_id, app_id, kind, status, build_id, deployment_id, revision, triggered_by)
SELECT e.project_id, a.environment_id, a.id, @kind, @status, sqlc.narg(build_id)::uuid, sqlc.narg(deployment_id)::uuid,
  sqlc.narg(revision)::integer, sqlc.narg(triggered_by)::uuid
FROM apps a JOIN environments e ON e.id = a.environment_id WHERE a.id = @app_id
RETURNING *;

-- name: AttachRunDeployment :exec
UPDATE deploy_runs SET status = 'deploying', deployment_id = @deployment_id, revision = @revision WHERE id = @id;

-- name: SetRunStatus :exec
UPDATE deploy_runs SET status = @status WHERE id = @id;

-- name: FinishRun :one
UPDATE deploy_runs SET status = @status, error = @error, finished_at = now()
WHERE id = @id AND status IN ('building', 'awaiting_approval', 'deploying')
RETURNING *;

-- name: EnvironmentLiveRuns :many
-- Each app's last deploy or rollback that succeeded, so the canvas can show when one goes live.
-- The last to finish, not to start: a run starts with its build, and a rollback can come and
-- go while that builds.
SELECT DISTINCT ON (app_id) app_id, id, revision FROM deploy_runs
WHERE environment_id = $1 AND status = 'succeeded' AND kind IN ('deploy', 'rollback')
ORDER BY app_id, finished_at DESC;

-- name: OpenRuns :many
SELECT * FROM deploy_runs WHERE status IN ('building', 'awaiting_approval', 'deploying') ORDER BY started_at;

-- name: GetRunForUpdate :one
SELECT * FROM deploy_runs WHERE id = $1 FOR UPDATE;

-- name: RunDetails :one
-- What a webhook payload says about a run.
SELECT r.id, r.kind, r.status, r.revision, r.error, r.started_at, r.finished_at, r.build_id,
  p.id AS project_id, p.name AS project_name, p.slug AS project_slug,
  e.id AS environment_id, e.name AS environment_name, a.id AS app_id, a.name AS app_name,
  COALESCE(u.email, '')::text AS triggered_by_email,
  COALESCE(b.commit_sha, '')::text AS commit_sha, COALESCE(b.commit_message, '')::text AS commit_message,
  COALESCE(rev.resolved_image, rev.spec->>'image', CASE WHEN b.image_digest <> '' THEN b.image || '@' || b.image_digest END, b.image, '')::text AS image
FROM deploy_runs r
JOIN projects p ON p.id = r.project_id
JOIN environments e ON e.id = r.environment_id
JOIN apps a ON a.id = r.app_id
LEFT JOIN users u ON u.id = r.triggered_by
LEFT JOIN builds b ON b.id = r.build_id
LEFT JOIN app_revisions rev ON rev.app_id = r.app_id AND rev.number = r.revision
WHERE r.id = $1;

-- name: RunDeployment :one
SELECT status, error, finished_at, in_place FROM deployments WHERE id = $1;

-- name: RunBuild :one
SELECT status, message, kind FROM builds WHERE id = $1;

-- name: AppHasPendingRequest :one
SELECT EXISTS (
  SELECT 1 FROM deploy_requests
  WHERE environment_id = @environment_id AND status = 'pending' AND (app_id = @app_id OR app_id IS NULL) AND build_id IS NULL
)::boolean;
