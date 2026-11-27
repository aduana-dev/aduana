-- name: GetUser :one
SELECT * FROM users WHERE id = $1;

-- name: GetOIDCUser :one
SELECT * FROM users WHERE oidc_issuer = $1 AND oidc_subject = $2;

-- name: CreateOIDCUser :one
INSERT INTO users (email, display_name, oidc_issuer, oidc_subject, role, idp_groups)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: UpdateOIDCUserProfile :exec
UPDATE users SET email = $2, display_name = $3, idp_groups = $4, last_login_at = now(), updated_at = now() WHERE id = $1;

-- name: ListUsers :many
SELECT u.id, u.email, u.display_name, u.role, u.disabled_at, u.last_login_at, u.created_at,
       COALESCE(array_agg(t.name ORDER BY t.name) FILTER (WHERE t.id IS NOT NULL), '{}')::text[] AS team_names
FROM users u
LEFT JOIN team_members m ON m.user_id = u.id
LEFT JOIN teams t ON t.id = m.team_id
GROUP BY u.id
ORDER BY lower(u.email);

-- name: UserDirectory :many
SELECT id, email, display_name FROM users WHERE disabled_at IS NULL ORDER BY lower(email);

-- name: SetUserRole :exec
UPDATE users SET role = $2, updated_at = now() WHERE id = $1;

-- name: LockOtherActiveAdmins :many
-- Locks the rows so two concurrent demotions can't each count the other as the survivor.
SELECT id FROM users WHERE role = 'admin' AND disabled_at IS NULL AND id <> $1 FOR UPDATE;

-- name: SetUserDisabled :exec
UPDATE users SET disabled_at = $2, updated_at = now() WHERE id = $1;

-- name: ProfileTeams :many
SELECT t.id, t.name, m.maintainer, m.source FROM team_members m JOIN teams t ON t.id = m.team_id
WHERE m.user_id = $1 ORDER BY lower(t.name);

-- name: TeamMappingsForClaims :many
SELECT m.claim_value, t.name AS team_name FROM oidc_team_mappings m JOIN teams t ON t.id = m.team_id
WHERE m.claim_value = ANY(@claims::text[]) ORDER BY lower(t.name);
