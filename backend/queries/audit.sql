-- name: InsertAuditEvent :one
INSERT INTO audit_events (actor_type, actor_id, actor_label, action, target_type, target_id,
                          project_id, outcome, changes, request_id, ip, user_agent)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
RETURNING id;

-- Every filter takes a list; an empty list doesn't filter. Who matches an actor's ID, or
-- its type for actors without one (aduana itself, or someone not signed in). An app
-- matches its own events and those of its builds and endpoints.
-- name: ListAuditEvents :many
SELECT * FROM audit_events
WHERE (sqlc.narg(before_seq)::bigint IS NULL OR seq < sqlc.narg(before_seq))
  AND (sqlc.narg(since)::timestamptz IS NULL OR occurred_at >= sqlc.narg(since))
  AND (sqlc.narg(until)::timestamptz IS NULL OR occurred_at < sqlc.narg(until))
  AND (coalesce(cardinality(@actions::text[]), 0) + coalesce(cardinality(@action_prefixes::text[]), 0) = 0
       OR action = ANY(@actions::text[]) OR action LIKE ANY(@action_prefixes::text[]))
  AND (coalesce(cardinality(@actor_ids::uuid[]), 0) + coalesce(cardinality(@actor_types::text[]), 0) = 0
       OR actor_id = ANY(@actor_ids::uuid[]) OR (actor_id IS NULL AND actor_type = ANY(@actor_types::text[])))
  AND (coalesce(cardinality(@project_ids::uuid[]), 0) = 0 OR project_id = ANY(@project_ids::uuid[]))
  AND (coalesce(cardinality(@app_ids::uuid[]), 0) = 0
       OR (target_type = 'app' AND target_id IN (SELECT x::text FROM unnest(@app_ids::uuid[]) x))
       OR (target_type = 'build' AND target_id IN (SELECT b.id::text FROM builds b WHERE b.app_id = ANY(@app_ids::uuid[])))
       OR (target_type = 'endpoint' AND target_id IN (SELECT n.id::text FROM endpoints n WHERE n.app_id = ANY(@app_ids::uuid[]))))
  AND (coalesce(cardinality(@outcomes::text[]), 0) = 0 OR outcome = ANY(@outcomes::text[]))
ORDER BY seq DESC
LIMIT @page_size;

-- Each action the log holds, read by skipping through the action index rather than
-- scanning every record.
-- name: AuditActions :many
WITH RECURSIVE a(action) AS (
  (SELECT e.action FROM audit_events e ORDER BY e.action LIMIT 1)
  UNION ALL
  SELECT (SELECT e.action FROM audit_events e WHERE e.action > a.action ORDER BY e.action LIMIT 1)
  FROM a WHERE a.action IS NOT NULL
)
SELECT a.action::text AS action FROM a WHERE a.action IS NOT NULL;

-- Each actor with an ID the log holds, as its latest record names it, found the same way.
-- name: AuditActors :many
WITH RECURSIVE a(actor_id) AS (
  (SELECT e.actor_id FROM audit_events e WHERE e.actor_id IS NOT NULL ORDER BY e.actor_id LIMIT 1)
  UNION ALL
  SELECT (SELECT e.actor_id FROM audit_events e WHERE e.actor_id > a.actor_id ORDER BY e.actor_id LIMIT 1)
  FROM a WHERE a.actor_id IS NOT NULL
)
SELECT l.actor_id::uuid AS actor_id, l.actor_type::text AS actor_type, l.actor_label::text AS actor_label
FROM a CROSS JOIN LATERAL (
  SELECT e.actor_id, e.actor_type, e.actor_label FROM audit_events e
  WHERE e.actor_id = a.actor_id ORDER BY e.occurred_at DESC LIMIT 1
) l
WHERE a.actor_id IS NOT NULL;

-- Projects and apps to filter the log by.
-- name: AuditProjects :many
SELECT id, name FROM projects ORDER BY lower(name);

-- name: AuditApps :many
SELECT a.id, a.name, e.name AS environment_name, p.id AS project_id, p.name AS project_name
FROM apps a JOIN environments e ON e.id = a.environment_id JOIN projects p ON p.id = e.project_id
ORDER BY lower(p.name), lower(a.name), lower(e.name);

-- name: LastSeal :one
SELECT seal_no, hash, event_occurred_at FROM audit_seals ORDER BY seal_no DESC LIMIT 1;

-- name: UnsealedEvents :many
SELECT e.* FROM audit_events e
WHERE e.occurred_at < @before AND e.occurred_at > @since
  AND NOT EXISTS (SELECT 1 FROM audit_seals s WHERE s.event_id = e.id)
ORDER BY e.seq
LIMIT @page_size;

-- name: InsertSeal :exec
INSERT INTO audit_seals (event_id, event_occurred_at, prev_hash, hash) VALUES ($1, $2, $3, $4);

-- name: SealsAfter :many
SELECT s.seal_no, s.event_id, s.prev_hash, s.hash,
       e.seq, e.occurred_at, e.actor_type, e.actor_id, e.actor_label, e.action, e.target_type,
       e.target_id, e.project_id, e.outcome, e.changes, e.request_id, e.ip, e.user_agent,
       (e.id IS NOT NULL)::boolean AS event_found
FROM audit_seals s
LEFT JOIN audit_events e ON e.id = s.event_id AND e.occurred_at = s.event_occurred_at
WHERE s.seal_no > @after
ORDER BY s.seal_no
LIMIT @page_size;
