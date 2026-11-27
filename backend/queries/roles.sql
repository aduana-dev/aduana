-- Roles come most powerful first: admin, then those reaching every project, then by how
-- many permissions they hold. Sign-in picks the first of a user's mapped roles in this order.

-- name: ListRoles :many
SELECT r.*, (SELECT count(*) FROM users u WHERE u.role = r.name)::int AS user_count
FROM roles r
ORDER BY r.name = 'admin' DESC, r.all_projects DESC, cardinality(r.permissions) DESC, lower(r.label);

-- name: GetRole :one
SELECT * FROM roles WHERE name = $1;

-- name: CreateRole :one
INSERT INTO roles (name, label, description, permissions, all_projects)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: UpdateRole :one
UPDATE roles SET label = $2, description = $3, permissions = $4, all_projects = $5, updated_at = now()
WHERE name = $1
RETURNING *;

-- name: DeleteRole :execrows
DELETE FROM roles WHERE name = $1;

-- name: DeleteRoleSessions :exec
-- Ends the sessions of the role's holders, who are left with no role when it goes.
DELETE FROM sessions WHERE user_id IN (SELECT id FROM users WHERE role = $1);

-- name: CountRoleUsers :one
SELECT count(*) FROM users WHERE role = $1;
