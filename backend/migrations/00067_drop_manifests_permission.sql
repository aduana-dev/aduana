-- +goose Up
-- app:manifests ("View rendered manifests") never guarded anything: no route or screen
-- shows manifests. It's taken away from everyone who held it.
DELETE FROM team_member_permissions WHERE permission = 'app:manifests';
UPDATE teams SET default_permissions = array_remove(default_permissions, 'app:manifests')
WHERE 'app:manifests' = ANY (default_permissions);
UPDATE environment_access SET permissions = array_remove(permissions, 'app:manifests')
WHERE 'app:manifests' = ANY (permissions);

-- +goose Down
SELECT 1; -- Who held it isn't kept.
