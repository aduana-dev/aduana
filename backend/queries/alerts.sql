-- name: EnsureAlertChecks :exec
-- Every observed cluster gets a schedule; clusters no longer observed keep theirs, unused.
INSERT INTO alert_checks (cluster_id)
SELECT id FROM clusters WHERE COALESCE((telemetry->>'enabled')::boolean, false)
ON CONFLICT (cluster_id) DO NOTHING;

-- name: ClaimAlertChecks :many
-- Each replica takes the observed clusters due now and moves them ahead, so no two
-- evaluate one at once.
UPDATE alert_checks c
SET next_check_at = now() + make_interval(secs => @interval_seconds::int)
WHERE c.cluster_id IN (
  SELECT d.cluster_id FROM alert_checks d JOIN clusters k ON k.id = d.cluster_id
  WHERE d.next_check_at <= now() AND COALESCE((k.telemetry->>'enabled')::boolean, false)
  ORDER BY d.next_check_at LIMIT 20 FOR UPDATE OF d SKIP LOCKED)
RETURNING c.cluster_id;

-- name: FinishAlertCheck :exec
UPDATE alert_checks SET checked_at = CASE WHEN @error::text = '' THEN now() ELSE checked_at END, error = @error::text
WHERE cluster_id = $1;

-- name: GetAlertCheck :one
SELECT * FROM alert_checks WHERE cluster_id = $1;

-- name: ClusterAlertApps :many
-- The apps on a cluster, with where they live, for evaluating its alerts.
SELECT a.id, a.name, a.environment_id, e.project_id, a.stopped_at
FROM apps a JOIN environments e ON e.id = a.environment_id
WHERE e.cluster_id = $1;

-- name: ClusterAlertRules :many
SELECT r.* FROM alert_rules r JOIN environments e ON e.id = r.environment_id WHERE e.cluster_id = $1;

-- name: EnvironmentAlertRules :many
SELECT * FROM alert_rules WHERE environment_id = $1 ORDER BY app_id NULLS FIRST, kind;

-- name: DeleteEnvironmentAlertRules :exec
DELETE FROM alert_rules WHERE environment_id = $1;

-- name: InsertAlertRule :exec
INSERT INTO alert_rules (environment_id, app_id, kind, enabled, threshold, window_minutes, min_requests)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: ClusterOpenAlerts :many
SELECT a.* FROM alerts a JOIN environments e ON e.id = a.environment_id
WHERE e.cluster_id = $1 AND a.resolved_at IS NULL;

-- name: OpenAlert :one
INSERT INTO alerts (project_id, environment_id, app_id, kind, threshold, window_minutes, value, peak)
VALUES ($1, $2, $3, $4, $5, $6, $7, $7)
ON CONFLICT (app_id, kind) WHERE resolved_at IS NULL AND kind <> 'custom' DO NOTHING
RETURNING *;

-- name: OpenCustomAlert :one
INSERT INTO alerts (project_id, environment_id, app_id, kind, threshold, window_minutes, value, peak, rule_id, rule_name, measure, comparison)
VALUES ($1, $2, $3, 'custom', $4, $5, $6, $6, $7, $8, $9, $10)
ON CONFLICT (app_id, rule_id) WHERE resolved_at IS NULL AND kind = 'custom' DO NOTHING
RETURNING *;

-- name: UpdateAlertValue :exec
UPDATE alerts SET value = @value::double precision,
  peak = CASE WHEN @higher_is_worse::boolean THEN GREATEST(peak, @value::double precision) ELSE LEAST(peak, @value::double precision) END
WHERE id = $1 AND resolved_at IS NULL;

-- name: ResolveAlert :one
UPDATE alerts SET resolved_at = now() WHERE id = $1 AND resolved_at IS NULL RETURNING *;

-- name: EnvironmentAlerts :many
-- Open alerts, then those resolved since @since, newest first.
SELECT * FROM alerts
WHERE environment_id = $1 AND (resolved_at IS NULL OR resolved_at >= @since::timestamptz)
ORDER BY resolved_at IS NOT NULL, opened_at DESC
LIMIT 200;

-- name: EnvironmentOpenAlerts :many
SELECT * FROM alerts WHERE environment_id = $1 AND resolved_at IS NULL ORDER BY opened_at;

-- name: AcknowledgeAlert :one
UPDATE alerts SET acknowledged_at = now(), acknowledged_by = @user_id, acknowledged_label = @label::text
WHERE id = $1 AND environment_id = $2 AND acknowledged_at IS NULL
RETURNING *;

-- name: EnvironmentCustomAlertRules :many
SELECT * FROM custom_alert_rules WHERE environment_id = $1 ORDER BY created_at;

-- name: ClusterCustomAlertRules :many
SELECT r.* FROM custom_alert_rules r JOIN environments e ON e.id = r.environment_id
WHERE e.cluster_id = $1 AND r.enabled;

-- name: CountCustomAlertRules :one
SELECT count(*) FROM custom_alert_rules WHERE environment_id = $1;

-- name: CreateCustomAlertRule :one
INSERT INTO custom_alert_rules (environment_id, app_id, name, enabled, measure, comparison, threshold, window_minutes, min_requests, route, method, status)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
RETURNING *;

-- name: UpdateCustomAlertRule :one
UPDATE custom_alert_rules SET app_id = $3, name = $4, enabled = $5, measure = $6, comparison = $7, threshold = $8,
  window_minutes = $9, min_requests = $10, route = $11, method = $12, status = $13, updated_at = now()
WHERE id = $1 AND environment_id = $2
RETURNING *;

-- name: DeleteCustomAlertRule :one
DELETE FROM custom_alert_rules WHERE id = $1 AND environment_id = $2 RETURNING *;

-- name: ResolveRuleAlerts :many
-- Closes a rule's open alerts when the rule is deleted or changed, so they don't linger.
UPDATE alerts SET resolved_at = now() WHERE rule_id = $1 AND resolved_at IS NULL RETURNING *;
