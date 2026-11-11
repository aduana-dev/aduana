-- name: EnvironmentAppsForUpdate :many
SELECT * FROM apps WHERE environment_id = $1 ORDER BY name FOR UPDATE;

-- name: EnvironmentApps :many
SELECT * FROM apps WHERE environment_id = $1 ORDER BY name;

-- name: EnvironmentOfApp :one
SELECT environment_id FROM apps WHERE id = $1;
