-- name: ListConnections :many
SELECT c.id, c.from_app_id, c.to_app_id, c.state, f.name AS from_name, t.name AS to_name
FROM connections c
JOIN apps f ON f.id = c.from_app_id
JOIN apps t ON t.id = c.to_app_id
WHERE c.environment_id = $1
ORDER BY c.created_at;

-- name: CreateConnection :one
INSERT INTO connections (environment_id, from_app_id, to_app_id, created_by) VALUES ($1, $2, $3, $4)
ON CONFLICT (from_app_id, to_app_id) DO UPDATE
  SET state = CASE WHEN connections.state = 'removing' THEN 'live' ELSE connections.state END
RETURNING *;

-- name: GetConnection :one
SELECT * FROM connections WHERE id = $1 AND environment_id = $2 FOR UPDATE;

-- name: DeleteConnection :exec
DELETE FROM connections WHERE id = $1;

-- name: MarkConnectionRemoving :exec
UPDATE connections SET state = 'removing' WHERE id = $1;

-- name: DropRemovedConnections :exec
DELETE FROM connections WHERE environment_id = $1 AND state = 'removing';

-- name: ActivateConnections :exec
UPDATE connections SET state = 'live' WHERE environment_id = $1 AND state = 'added';

-- name: EnvironmentAppsForUpdate :many
SELECT * FROM apps WHERE environment_id = $1 ORDER BY name FOR UPDATE;

-- name: EnvironmentApps :many
SELECT * FROM apps WHERE environment_id = $1 ORDER BY name;

-- name: EnvironmentOfApp :one
SELECT environment_id FROM apps WHERE id = $1;
