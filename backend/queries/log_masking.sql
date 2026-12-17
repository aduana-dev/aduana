-- name: ListLogMaskRules :many
SELECT * FROM log_mask_rules ORDER BY created_at, id;

-- name: GetLogMaskRule :one
SELECT * FROM log_mask_rules WHERE id = $1;

-- name: CountLogMaskRules :one
SELECT count(*) FROM log_mask_rules;

-- name: CreateLogMaskRule :one
INSERT INTO log_mask_rules (name, pattern, created_by) VALUES ($1, $2, $3) RETURNING *;

-- name: UpdateLogMaskRule :one
UPDATE log_mask_rules SET name = $2, pattern = $3, updated_at = now() WHERE id = $1 RETURNING *;

-- name: DeleteLogMaskRule :one
DELETE FROM log_mask_rules WHERE id = $1 RETURNING *;
