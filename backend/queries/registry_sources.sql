-- name: CreateRegistrySource :one
INSERT INTO registry_sources (id, name, provider, address, username, secret_cipher, secret_dek, insecure, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING *;

-- name: ListRegistrySources :many
SELECT * FROM registry_sources ORDER BY lower(name);

-- name: GetRegistrySource :one
SELECT * FROM registry_sources WHERE id = $1;

-- name: GetRegistrySourceForUpdate :one
SELECT * FROM registry_sources WHERE id = $1 FOR UPDATE;

-- name: UpdateRegistrySource :exec
UPDATE registry_sources SET name = $2, provider = $3, address = $4, username = $5, secret_cipher = $6, secret_dek = $7,
  insecure = $8, updated_at = now(), refreshed_at = NULL
WHERE id = $1;

-- name: DeleteRegistrySource :exec
DELETE FROM registry_sources WHERE id = $1;

-- name: MarkRegistrySourceRefreshed :exec
UPDATE registry_sources SET refreshed_at = now() WHERE id = $1;

-- name: EnvironmentsWithDeployedApps :many
SELECT e.* FROM environments e
WHERE EXISTS (SELECT 1 FROM apps a WHERE a.environment_id = e.id AND a.deployed_revision IS NOT NULL);
