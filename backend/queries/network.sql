-- name: ListNetworkDestinations :many
SELECT * FROM network_destinations ORDER BY name;

-- name: GetNetworkDestination :one
SELECT * FROM network_destinations WHERE id = $1;

-- name: CreateNetworkDestination :one
INSERT INTO network_destinations (name, description, cidrs, except_cidrs, default_egress, created_by) VALUES ($1, $2, $3, $4, $5, $6) RETURNING *;

-- name: UpdateNetworkDestination :one
UPDATE network_destinations SET name = $2, description = $3, cidrs = $4, except_cidrs = $5, default_egress = $6, updated_at = now() WHERE id = $1 RETURNING *;

-- name: DeleteNetworkDestination :exec
DELETE FROM network_destinations WHERE id = $1;

-- name: DefaultEgressDestinations :many
SELECT id FROM network_destinations WHERE default_egress ORDER BY name;

-- name: NetworkDestinationsByID :many
SELECT id, cidrs, except_cidrs FROM network_destinations WHERE id = ANY(@ids::uuid[]);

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

-- name: ClearObservedNetworkPolicies :exec
DELETE FROM observed_network_policies WHERE cluster_id = $1;

-- name: InsertObservedNetworkPolicy :exec
INSERT INTO observed_network_policies (cluster_id, namespace, name, namespace_labels, spec) VALUES ($1, $2, $3, $4, $5);

-- name: ListObservedNetworkPolicies :many
SELECT namespace, name, namespace_labels, spec FROM observed_network_policies WHERE cluster_id = $1 ORDER BY namespace, name;

-- name: ClusterEnvironmentIDs :many
SELECT id FROM environments WHERE cluster_id = $1;

-- name: NetworkDestinationNames :many
SELECT id, name FROM network_destinations;

-- name: UpsertClusterLabelCatalog :exec
INSERT INTO cluster_label_catalog (cluster_id, namespaces, pod_labels) VALUES ($1, $2, $3)
ON CONFLICT (cluster_id) DO UPDATE SET namespaces = EXCLUDED.namespaces, pod_labels = EXCLUDED.pod_labels, updated_at = now();

-- name: GetClusterLabelCatalog :one
SELECT namespaces, pod_labels FROM cluster_label_catalog WHERE cluster_id = $1;

-- name: ClusterEnvironments :many
SELECT e.id, e.name, e.namespace, p.id AS project_id, p.name AS project_name
FROM environments e JOIN projects p ON p.id = e.project_id
WHERE e.cluster_id = $1
ORDER BY p.name, e.name;

-- name: ClusterAppNames :many
SELECT a.environment_id, a.name
FROM apps a JOIN environments e ON e.id = a.environment_id
WHERE e.cluster_id = $1
ORDER BY a.name;

-- name: SetEnvironmentDefaultEgress :exec
UPDATE environments SET default_egress_applied = @applied::uuid[] WHERE id = @id;
