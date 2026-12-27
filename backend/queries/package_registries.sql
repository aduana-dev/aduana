-- name: ListPackageRegistries :many
SELECT * FROM package_registries ORDER BY kind, lower(name);

-- name: GetPackageRegistryForUpdate :one
SELECT * FROM package_registries WHERE id = $1 FOR UPDATE;

-- name: CreatePackageRegistry :one
INSERT INTO package_registries (id, name, kind, address, scope, username, secret_cipher, secret_dek, certificate, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING *;

-- name: UpdatePackageRegistry :exec
UPDATE package_registries SET name = $2, address = $3, scope = $4, username = $5, secret_cipher = $6, secret_dek = $7,
  certificate = $8, updated_at = now()
WHERE id = $1;

-- name: DeletePackageRegistry :exec
DELETE FROM package_registries WHERE id = $1;
