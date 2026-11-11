-- name: ListNetworkDestinations :many
SELECT * FROM network_destinations ORDER BY name;

-- name: GetNetworkDestination :one
SELECT * FROM network_destinations WHERE id = $1;

-- name: CreateNetworkDestination :one
INSERT INTO network_destinations (name, description, cidrs, created_by) VALUES ($1, $2, $3, $4) RETURNING *;

-- name: UpdateNetworkDestination :one
UPDATE network_destinations SET name = $2, description = $3, cidrs = $4, updated_at = now() WHERE id = $1 RETURNING *;

-- name: DeleteNetworkDestination :exec
DELETE FROM network_destinations WHERE id = $1;

-- name: NetworkDestinationsByID :many
SELECT id, cidrs FROM network_destinations WHERE id = ANY(@ids::uuid[]);

-- name: AppsUsingNetworkDestination :many
-- Apps whose latest or deployed revision uses the destination.
SELECT DISTINCT p.name AS project_name, e.name AS environment_name, a.name AS app_name
FROM apps a
JOIN environments e ON e.id = a.environment_id
JOIN projects p ON p.id = e.project_id
JOIN app_revisions r ON r.app_id = a.id AND (r.number = a.latest_revision OR r.number = a.deployed_revision)
WHERE strpos(r.spec->>'network', @id::text) > 0
ORDER BY 1, 2, 3
LIMIT 20;
