-- name: EnsureAlertChecks :exec
-- Every cluster gets a schedule: usage alerts need only its agent, request alerts its
-- telemetry too.
INSERT INTO alert_checks (cluster_id)
SELECT id FROM clusters
ON CONFLICT (cluster_id) DO NOTHING;

-- name: ClaimAlertChecks :many
-- Each replica takes the clusters due now and moves them ahead, so no two evaluate one
-- at once.
UPDATE alert_checks c
SET next_check_at = now() + make_interval(secs => @interval_seconds::int)
WHERE c.cluster_id IN (
  SELECT d.cluster_id FROM alert_checks d
  WHERE d.next_check_at <= now()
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
INSERT INTO alert_rules (environment_id, app_id, kind, enabled, threshold, window_minutes, min_requests, disabled_from, disabled_until)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: EndedAlertRuleRanges :many
-- Rules whose time off has run out, to turn back on.
SELECT r.*, e.project_id FROM alert_rules r JOIN environments e ON e.id = r.environment_id
WHERE e.cluster_id = $1 AND r.disabled_until <= now();

-- name: ClearAlertRuleRange :execrows
UPDATE alert_rules SET disabled_from = NULL, disabled_until = NULL, updated_at = now()
WHERE environment_id = @environment_id AND app_id IS NOT DISTINCT FROM sqlc.narg(app_id)::uuid AND kind = @kind AND disabled_until <= now();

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

-- name: OpenAlertsIn :many
-- Some environments' open alerts, newest first, for the Observability page across projects.
SELECT * FROM alerts WHERE environment_id = ANY(@environment_ids::uuid[]) AND resolved_at IS NULL
ORDER BY opened_at DESC
LIMIT 500;

-- name: AcknowledgeAlert :one
-- Acknowledging closes the alert. If its rule still holds at the next check, a new one opens.
UPDATE alerts SET acknowledged_at = now(), acknowledged_by = @user_id, acknowledged_label = @label::text, resolved_at = now()
WHERE id = $1 AND environment_id = $2 AND resolved_at IS NULL
RETURNING *;

-- name: GetEnvironmentAlert :one
SELECT * FROM alerts WHERE id = $1 AND environment_id = $2;

-- name: UpsertAlertSilence :one
INSERT INTO alert_silences (environment_id, app_id, kind, rule_id, rule_name, disabled_from, disabled_until, created_by, created_label)
VALUES ($1, $2, $3, $4, $5, @disabled_from::timestamptz, sqlc.narg(disabled_until)::timestamptz, $6, $7)
ON CONFLICT (app_id, kind, rule_id) DO UPDATE SET rule_name = EXCLUDED.rule_name, disabled_from = EXCLUDED.disabled_from,
  disabled_until = EXCLUDED.disabled_until, created_by = EXCLUDED.created_by, created_label = EXCLUDED.created_label, created_at = now()
RETURNING *;

-- name: ClusterAlertSilences :many
-- The silences in force now on a cluster's apps.
SELECT s.* FROM alert_silences s JOIN environments e ON e.id = s.environment_id
WHERE e.cluster_id = $1 AND s.disabled_from <= now() AND (s.disabled_until IS NULL OR s.disabled_until > now());

-- name: EnvironmentAlertSilences :many
-- Those in force and those still to come.
SELECT * FROM alert_silences WHERE environment_id = $1 AND (disabled_until IS NULL OR disabled_until > now())
ORDER BY disabled_from, created_at;

-- name: DeleteAlertSilence :one
DELETE FROM alert_silences WHERE id = $1 AND environment_id = $2 RETURNING *;

-- name: EndedAlertSilences :many
SELECT s.*, e.project_id FROM alert_silences s JOIN environments e ON e.id = s.environment_id
WHERE e.cluster_id = $1 AND s.disabled_until <= now();

-- name: DeleteEndedAlertSilence :execrows
DELETE FROM alert_silences WHERE id = $1 AND disabled_until <= now();

-- name: EnvironmentCustomAlertRules :many
SELECT * FROM custom_alert_rules WHERE environment_id = $1 ORDER BY created_at;

-- name: ClusterCustomAlertRules :many
SELECT r.* FROM custom_alert_rules r JOIN environments e ON e.id = r.environment_id
WHERE e.cluster_id = $1 AND r.enabled AND NOT COALESCE(r.disabled_from <= now() AND r.disabled_until > now(), false);

-- name: CountCustomAlertRules :one
SELECT count(*) FROM custom_alert_rules WHERE environment_id = $1;

-- name: CreateCustomAlertRule :one
INSERT INTO custom_alert_rules (environment_id, app_id, name, enabled, measure, comparison, threshold, window_minutes, min_requests, route, method, status, disabled_from, disabled_until)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
RETURNING *;

-- name: UpdateCustomAlertRule :one
UPDATE custom_alert_rules SET app_id = $3, name = $4, enabled = $5, measure = $6, comparison = $7, threshold = $8,
  window_minutes = $9, min_requests = $10, route = $11, method = $12, status = $13, disabled_from = $14, disabled_until = $15, updated_at = now()
WHERE id = $1 AND environment_id = $2
RETURNING *;

-- name: DeleteCustomAlertRule :one
DELETE FROM custom_alert_rules WHERE id = $1 AND environment_id = $2 RETURNING *;

-- name: ResolveRuleAlerts :many
-- Closes a rule's open alerts when the rule is deleted or changed, so they don't linger.
UPDATE alerts SET resolved_at = now() WHERE rule_id = $1 AND resolved_at IS NULL RETURNING *;

-- name: EndedCustomAlertRuleRanges :many
SELECT r.*, e.project_id FROM custom_alert_rules r JOIN environments e ON e.id = r.environment_id
WHERE e.cluster_id = $1 AND r.disabled_until <= now();

-- name: ClearCustomAlertRuleRange :execrows
UPDATE custom_alert_rules SET disabled_from = NULL, disabled_until = NULL, updated_at = now()
WHERE id = $1 AND disabled_until <= now();

-- name: ClusterResourceUsage :many
-- What each app on a cluster uses now, as its agent last reported.
SELECT s.app_id, s.cpu_millicores, s.memory_bytes, s.cpu_request_millicores, s.memory_limit_bytes, s.volumes
FROM workload_status s JOIN apps a ON a.id = s.app_id JOIN environments e ON e.id = a.environment_id
WHERE e.cluster_id = $1;

-- name: ClusterResourceBreaches :many
SELECT b.* FROM resource_breaches b JOIN apps a ON a.id = b.app_id JOIN environments e ON e.id = a.environment_id
WHERE e.cluster_id = $1;

-- name: StartResourceBreach :exec
INSERT INTO resource_breaches (app_id, kind) VALUES ($1, $2) ON CONFLICT (app_id, kind) DO NOTHING;

-- name: EndResourceBreach :exec
DELETE FROM resource_breaches WHERE app_id = $1 AND kind = $2;
