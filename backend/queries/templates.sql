-- name: CreateTemplate :one
INSERT INTO templates (name, description, category, icon_url, owner_id)
VALUES (@name, @description, @category, @icon_url, @owner_id)
RETURNING *;

-- name: GetTemplate :one
SELECT * FROM templates WHERE id = $1;

-- name: GetTemplateForUpdate :one
SELECT * FROM templates WHERE id = $1 FOR UPDATE;

-- name: ListTemplates :many
-- Every template, with its owner and how often it was deployed. Callers filter by access.
SELECT t.*, COALESCE(u.email, '')::text AS owner_email,
       (SELECT count(*) FROM template_instances i WHERE i.template_id = t.id)::bigint AS deploys,
       (SELECT count(DISTINCT i.environment_id) FROM template_instances i WHERE i.template_id = t.id)::bigint AS environments,
       v.doc AS latest_doc
FROM templates t
LEFT JOIN users u ON u.id = t.owner_id
LEFT JOIN template_versions v ON v.template_id = t.id AND v.version = t.latest_version
ORDER BY lower(t.name);

-- name: UpdateTemplateInfo :exec
UPDATE templates SET name = @name, description = @description, category = @category, icon_url = @icon_url, updated_at = now()
WHERE id = @id;

-- name: SaveTemplateDraft :exec
UPDATE templates SET draft = @draft, updated_at = now() WHERE id = @id;

-- name: SetTemplateVisibility :exec
UPDATE templates SET visibility = @visibility, updated_at = now() WHERE id = @id;

-- name: SetTemplateArchived :exec
UPDATE templates SET archived_at = CASE WHEN @archived::bool THEN now() END, updated_at = now() WHERE id = @id;

-- name: PublishTemplateVersion :exec
INSERT INTO template_versions (template_id, version, doc, notes, published_by)
VALUES (@template_id, @version, @doc, @notes, @published_by);

-- name: SetTemplateLatestVersion :exec
UPDATE templates SET latest_version = @version, updated_at = now() WHERE id = @id;

-- name: ListTemplateVersions :many
SELECT v.version, v.notes, v.published_at, COALESCE(u.email, '')::text AS published_by_email
FROM template_versions v LEFT JOIN users u ON u.id = v.published_by
WHERE v.template_id = $1
ORDER BY v.version DESC;

-- name: GetTemplateVersion :one
SELECT * FROM template_versions WHERE template_id = $1 AND version = $2;

-- name: ListTemplateGrants :many
-- Grants with the name of the team or person they're for.
SELECT g.subject_kind, g.subject_id, g.level,
       COALESCE(t.name, u.display_name, u.email, '')::text AS subject_name,
       COALESCE(u.email, '')::text AS subject_email
FROM template_grants g
LEFT JOIN teams t ON g.subject_kind = 'team' AND t.id = g.subject_id
LEFT JOIN users u ON g.subject_kind = 'user' AND u.id = g.subject_id
WHERE g.template_id = $1
ORDER BY g.subject_kind, lower(COALESCE(t.name, u.email, ''));

-- name: DeleteTemplateGrants :exec
DELETE FROM template_grants WHERE template_id = $1;

-- name: AddTemplateGrant :exec
INSERT INTO template_grants (template_id, subject_kind, subject_id, level) VALUES ($1, $2, $3, $4);

-- name: UserTemplateGrants :many
-- What a user was granted on templates, directly or through their teams.
SELECT g.template_id, g.level FROM template_grants g
WHERE (g.subject_kind = 'user' AND g.subject_id = @user_id)
   OR (g.subject_kind = 'team' AND g.subject_id IN (SELECT m.team_id FROM team_members m WHERE m.user_id = @user_id));

-- name: TeamExists :one
SELECT EXISTS (SELECT 1 FROM teams WHERE id = $1);

-- name: ActiveUserExists :one
SELECT EXISTS (SELECT 1 FROM users WHERE id = $1 AND disabled_at IS NULL);
