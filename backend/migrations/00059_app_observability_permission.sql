-- +goose Up
-- app:logs becomes app:observability: one permission for an app's live logs and for the
-- environment's Observability view (metrics, stored logs and traces). Whoever could read
-- logs keeps the same reach, environments included.
UPDATE team_member_permissions SET permission = 'app:observability' WHERE permission = 'app:logs';
UPDATE teams SET default_permissions = array_replace(default_permissions, 'app:logs', 'app:observability')
WHERE 'app:logs' = ANY (default_permissions);
UPDATE roles SET permissions = array_replace(permissions, 'app:logs', 'app:observability')
WHERE 'app:logs' = ANY (permissions);

-- +goose Down
UPDATE team_member_permissions SET permission = 'app:logs' WHERE permission = 'app:observability';
UPDATE teams SET default_permissions = array_replace(default_permissions, 'app:observability', 'app:logs')
WHERE 'app:observability' = ANY (default_permissions);
UPDATE roles SET permissions = array_replace(permissions, 'app:observability', 'app:logs')
WHERE 'app:observability' = ANY (permissions);
