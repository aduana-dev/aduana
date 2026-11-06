-- name: ListProjects :many
SELECT * FROM projects ORDER BY lower(name);

-- name: GetProject :one
SELECT * FROM projects WHERE id = $1;

-- name: CreateProject :one
INSERT INTO projects (name, slug, created_by) VALUES ($1, $2, $3) RETURNING *;

-- name: DeleteProject :exec
DELETE FROM projects WHERE id = $1;
