-- name: ListFeedback :many
-- Feedback with its votes: open and planned by most votes, done and declined by when they
-- got there. At most max_rows of each status. A search keeps what shares any word with it,
-- the closest first, so a differently worded duplicate still turns up.
WITH input AS (
  SELECT @search::text AS search,
    replace(plainto_tsquery('english', @search::text)::text, ' & ', ' | ')::tsquery AS words
), found AS (
  SELECT f.id,
    ts_rank(to_tsvector('english', f.title || ' ' || f.title || ' ' || f.details), i.words) AS rank,
    (SELECT count(*) FROM feedback_votes v WHERE v.feedback_id = f.id) AS votes
  FROM feedback f, input i
  WHERE (@status::text = '' OR f.status = @status::text)
    AND (i.search = '' OR to_tsvector('english', f.title || ' ' || f.details) @@ i.words
      OR strpos(lower(f.title || ' ' || f.details), lower(i.search)) > 0)
), ranked AS (
  SELECT f.id, n.votes, n.rank,
    row_number() OVER (PARTITION BY f.status ORDER BY n.rank DESC,
      CASE WHEN f.status IN ('open', 'planned') THEN n.votes END DESC NULLS LAST,
      f.status_changed_at DESC, f.id DESC) AS place
  FROM found n JOIN feedback f ON f.id = n.id
)
SELECT f.id, f.kind, f.title, f.details, f.status, f.reason, f.via, f.created_at, f.status_changed_at,
  coalesce(nullif(u.display_name, ''), u.email, '')::text AS author,
  r.votes,
  EXISTS (SELECT 1 FROM feedback_votes v WHERE v.feedback_id = f.id AND v.user_id = @user_id) AS voted
FROM ranked r
JOIN feedback f ON f.id = r.id
LEFT JOIN users u ON u.id = f.created_by
WHERE r.place <= @max_rows::int
ORDER BY r.rank DESC, r.place, f.id;

-- name: CountFeedback :many
SELECT status, count(*) AS count FROM feedback GROUP BY status;

-- name: GetFeedback :one
SELECT f.id, f.kind, f.title, f.details, f.status, f.reason, f.via, f.created_at, f.status_changed_at,
  coalesce(nullif(u.display_name, ''), u.email, '')::text AS author,
  (SELECT count(*) FROM feedback_votes v WHERE v.feedback_id = f.id) AS votes,
  EXISTS (SELECT 1 FROM feedback_votes v WHERE v.feedback_id = f.id AND v.user_id = @user_id) AS voted
FROM feedback f
LEFT JOIN users u ON u.id = f.created_by
WHERE f.id = @id;

-- name: LockFeedback :one
SELECT * FROM feedback WHERE id = $1 FOR UPDATE;

-- name: CreateFeedback :one
INSERT INTO feedback (kind, title, details, via, created_by) VALUES ($1, $2, $3, $4, $5) RETURNING *;

-- name: SetFeedbackStatus :exec
UPDATE feedback SET status = $2, reason = $3, status_changed_at = now() WHERE id = $1;

-- name: AddFeedbackVote :execrows
INSERT INTO feedback_votes (feedback_id, user_id) VALUES ($1, $2) ON CONFLICT DO NOTHING;

-- name: RemoveFeedbackVote :execrows
DELETE FROM feedback_votes WHERE feedback_id = $1 AND user_id = $2;

-- name: DeleteFeedback :one
DELETE FROM feedback WHERE id = $1 RETURNING *;
