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
       COALESCE(h.succeeded, 0)::bigint AS succeeded, COALESCE(h.failed, 0)::bigint AS failed,
       v.doc AS latest_doc
FROM templates t
LEFT JOIN users u ON u.id = t.owner_id
LEFT JOIN template_versions v ON v.template_id = t.id AND v.version = t.latest_version
LEFT JOIN (
  -- A deploy of a template succeeded once every app it made was first deployed and became
  -- healthy, and failed when one of those first deployments failed. Others are pending.
  SELECT x.template_id, count(*) FILTER (WHERE x.outcome = 'succeeded') AS succeeded,
         count(*) FILTER (WHERE x.outcome = 'failed') AS failed
  FROM (
    SELECT i.template_id,
           CASE WHEN bool_or(fd.status = 'failed') THEN 'failed'
                WHEN bool_and(fd.status = 'applied' AND ws.phase = 'healthy') THEN 'succeeded'
                ELSE 'pending' END AS outcome
    FROM template_instances i
    JOIN apps a ON a.template_instance_id = i.id
    LEFT JOIN LATERAL (SELECT d.status FROM deployments d WHERE d.app_id = a.id ORDER BY d.created_at LIMIT 1) fd ON true
    LEFT JOIN workload_status ws ON ws.app_id = a.id
    GROUP BY i.id, i.template_id
  ) x
  GROUP BY x.template_id
) h ON h.template_id = t.id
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
INSERT INTO template_versions (template_id, version, doc, notes, published_by, importance)
VALUES (@template_id, @version, @doc, @notes, @published_by, @importance);

-- name: SetTemplateVersionImportance :execrows
UPDATE template_versions SET importance = @importance WHERE template_id = @template_id AND version = @version;

-- name: SetTemplateLatestVersion :exec
UPDATE templates SET latest_version = @version, updated_at = now() WHERE id = @id;

-- name: ListTemplateVersions :many
SELECT v.version, v.notes, v.importance, v.published_at, COALESCE(u.email, '')::text AS published_by_email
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

-- name: CreateTemplateInstance :one
INSERT INTO template_instances (template_id, version, environment_id, created_by)
VALUES (@template_id, @version, @environment_id, @created_by)
RETURNING *;

-- name: SetAppTemplate :exec
UPDATE apps SET template_instance_id = @instance_id, template_service = @service WHERE id = @id;

-- name: UngroupTemplateInstance :execrows
UPDATE apps SET template_instance_id = NULL, template_service = NULL
WHERE template_instance_id = @instance_id AND environment_id = @environment_id;

-- name: EnvironmentTemplateInstances :many
-- The template deploys an environment's apps came from, to group them on the canvas, with
-- the template's newest version, for the notice that one is available.
SELECT i.id, i.version, i.dismissed_version, t.id AS template_id, t.name AS template_name, t.latest_version,
       COALESCE(v.importance, 'normal')::text AS latest_importance, COALESCE(v.notes, '')::text AS latest_notes
FROM template_instances i JOIN templates t ON t.id = i.template_id
LEFT JOIN template_versions v ON v.template_id = t.id AND v.version = t.latest_version
WHERE i.environment_id = $1 AND EXISTS (SELECT 1 FROM apps a WHERE a.template_instance_id = i.id);

-- name: GetTemplateInstance :one
SELECT * FROM template_instances WHERE id = $1 AND environment_id = $2;

-- name: GetTemplateInstanceForUpdate :one
SELECT * FROM template_instances WHERE id = $1 AND environment_id = $2 FOR UPDATE;

-- name: TemplateInstanceApps :many
SELECT * FROM apps WHERE template_instance_id = $1 ORDER BY created_at;

-- name: SetTemplateInstanceVersion :exec
UPDATE template_instances SET version = @version, dismissed_version = 0 WHERE id = @id;

-- name: DismissTemplateInstance :exec
UPDATE template_instances SET dismissed_version = @version WHERE id = @id;

-- name: TemplateDeploys :many
-- Where a template runs, for its managers: each deploy that still has apps.
SELECT i.id, i.version, i.created_at, e.id AS environment_id, e.name AS environment_name, p.id AS project_id, p.name AS project_name,
       (SELECT count(*) FROM apps a WHERE a.template_instance_id = i.id)::bigint AS apps
FROM template_instances i
JOIN environments e ON e.id = i.environment_id
JOIN projects p ON p.id = e.project_id
WHERE i.template_id = $1 AND EXISTS (SELECT 1 FROM apps a WHERE a.template_instance_id = i.id)
ORDER BY i.version, p.name, e.name;
