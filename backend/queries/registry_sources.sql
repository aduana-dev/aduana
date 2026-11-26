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

-- name: ImageUses :many
-- Every app at its latest and its running revision, with the image each one names.
SELECT a.id AS app_id, a.name AS app_name, e.id AS environment_id, e.name AS environment_name,
       e.cluster_id, c.name AS cluster_name, p.id AS project_id, p.name AS project_name,
       (r.number = a.latest_revision)::boolean AS latest,
       (a.deployed_revision IS NOT NULL AND r.number = a.deployed_revision)::boolean AS deployed,
       (a.stopped_at IS NOT NULL)::boolean AS stopped,
       EXISTS (SELECT 1 FROM repo_links l WHERE l.app_id = a.id)::boolean AS built,
       COALESCE(r.spec->>'image', '')::text AS image, r.resolved_image
FROM apps a
JOIN environments e ON e.id = a.environment_id
JOIN projects p ON p.id = e.project_id
JOIN clusters c ON c.id = e.cluster_id
JOIN app_revisions r ON r.app_id = a.id AND (r.number = a.latest_revision OR r.number = a.deployed_revision)
ORDER BY p.name, e.name, a.name, r.number DESC;

-- name: ListImageSizes :many
SELECT * FROM image_sizes;

-- name: UpsertImageSize :exec
INSERT INTO image_sizes (image, size_bytes, layers, platform, error) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (image) DO UPDATE SET size_bytes = EXCLUDED.size_bytes, layers = EXCLUDED.layers,
  platform = EXCLUDED.platform, error = EXCLUDED.error, checked_at = now();

-- name: PruneImageSizes :exec
-- Sizes of images no app has named for a month.
DELETE FROM image_sizes WHERE checked_at < now() - interval '30 days' AND NOT (image = ANY (@in_use::text[]));
