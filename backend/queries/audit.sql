-- name: InsertAuditEvent :one
INSERT INTO audit_events (actor_type, actor_id, actor_label, action, target_type, target_id,
                          project_id, outcome, changes, request_id, ip, user_agent)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
RETURNING id;

-- name: ListAuditEvents :many
SELECT * FROM audit_events
WHERE (sqlc.narg(before_seq)::bigint IS NULL OR seq < sqlc.narg(before_seq))
  AND (sqlc.narg(action)::text IS NULL OR action LIKE sqlc.narg(action) || '%')
  AND (sqlc.narg(actor_id)::uuid IS NULL OR actor_id = sqlc.narg(actor_id))
  AND (sqlc.narg(project_id)::uuid IS NULL OR project_id = sqlc.narg(project_id))
  AND (sqlc.narg(outcome)::text IS NULL OR outcome = sqlc.narg(outcome))
ORDER BY seq DESC
LIMIT @page_size;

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
