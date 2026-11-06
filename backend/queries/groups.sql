-- name: ListGroups :many
SELECT g.*, (SELECT count(*) FROM group_members m WHERE m.group_id = g.id) AS member_count
FROM groups g ORDER BY g.is_system DESC, lower(g.name);

-- name: GetGroup :one
SELECT * FROM groups WHERE id = $1;

-- name: GetGroupForUpdate :one
SELECT * FROM groups WHERE id = $1 FOR UPDATE;

-- name: GetAdminGroupForUpdate :one
SELECT * FROM groups WHERE is_system AND name = 'Admin' FOR UPDATE;

-- name: CreateGroup :one
INSERT INTO groups (name, created_by) VALUES ($1, $2) RETURNING *;

-- name: RenameGroup :exec
UPDATE groups SET name = $2, updated_at = now() WHERE id = $1;

-- name: DeleteGroup :exec
DELETE FROM groups WHERE id = $1;

-- name: ListGroupPermissions :many
SELECT permission FROM group_permissions WHERE group_id = $1 ORDER BY permission;

-- name: ClearGroupPermissions :exec
DELETE FROM group_permissions WHERE group_id = $1;

-- name: AddGroupPermission :exec
INSERT INTO group_permissions (group_id, permission) VALUES ($1, $2);

-- name: SetGroupAllProjects :exec
UPDATE groups SET all_projects = $2, updated_at = now() WHERE id = $1;

-- name: ListGroupScopes :many
SELECT project_id FROM group_scopes WHERE group_id = $1;

-- name: ClearGroupScopes :exec
DELETE FROM group_scopes WHERE group_id = $1;

-- name: AddGroupScope :exec
INSERT INTO group_scopes (group_id, project_id) VALUES ($1, $2);

-- name: ListGroupMembers :many
SELECT u.id, u.email, u.display_name, u.disabled_at, m.source
FROM group_members m JOIN users u ON u.id = m.user_id
WHERE m.group_id = $1 ORDER BY lower(u.email);

-- name: AddGroupMember :exec
INSERT INTO group_members (group_id, user_id, source) VALUES ($1, $2, $3)
ON CONFLICT (group_id, user_id) DO UPDATE SET source = EXCLUDED.source;

-- name: AddOIDCGroupMember :exec
INSERT INTO group_members (group_id, user_id, source) VALUES ($1, $2, 'oidc')
ON CONFLICT (group_id, user_id) DO NOTHING;

-- name: RemoveGroupMember :execrows
DELETE FROM group_members WHERE group_id = $1 AND user_id = $2;

-- name: CountActiveMembersExcept :one
SELECT count(*) FROM group_members m JOIN users u ON u.id = m.user_id
WHERE m.group_id = $1 AND u.disabled_at IS NULL AND u.id <> $2;

-- name: IsGroupMember :one
SELECT EXISTS (SELECT 1 FROM group_members WHERE group_id = $1 AND user_id = $2);

-- name: UserGrants :many
SELECT g.id AS group_id, g.all_projects, p.permission
FROM group_members m
JOIN groups g ON g.id = m.group_id
JOIN group_permissions p ON p.group_id = g.id
WHERE m.user_id = $1;

-- name: UserGroupScopes :many
SELECT s.group_id, s.project_id
FROM group_members m JOIN group_scopes s ON s.group_id = m.group_id
WHERE m.user_id = $1;

-- name: ListOIDCMappings :many
SELECT m.id, m.claim_value, m.group_id, g.name AS group_name
FROM oidc_group_mappings m JOIN groups g ON g.id = m.group_id
ORDER BY m.claim_value, g.name;

-- name: CreateOIDCMapping :one
INSERT INTO oidc_group_mappings (claim_value, group_id) VALUES ($1, $2) RETURNING *;

-- name: DeleteOIDCMapping :execrows
DELETE FROM oidc_group_mappings WHERE id = $1;

-- name: GroupsForClaims :many
SELECT DISTINCT group_id FROM oidc_group_mappings WHERE claim_value = ANY(@claims::text[]);

-- name: UserOIDCGroups :many
SELECT group_id FROM group_members WHERE user_id = $1 AND source = 'oidc';
