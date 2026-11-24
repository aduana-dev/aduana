-- +goose Up

-- What each instance's volume holds, as the agent reads it from the kubelet:
-- [{"instance": "db-0", "claim": "data-x-db-0", "usedBytes": 1, "capacityBytes": 2}].
-- '[]' until an agent that reports volumes sends status.
ALTER TABLE workload_status ADD COLUMN volumes jsonb NOT NULL DEFAULT '[]';

-- app:network_policies is gone: whoever can change an app can change its network policies.
DELETE FROM team_member_permissions WHERE permission = 'app:network_policies';
UPDATE teams SET default_permissions = array_remove(default_permissions, 'app:network_policies')
WHERE 'app:network_policies' = ANY (default_permissions);
UPDATE roles SET permissions = array_remove(permissions, 'app:network_policies')
WHERE 'app:network_policies' = ANY (permissions);

-- +goose Down
-- Whoever could change apps could change their network policies, so they keep that.
INSERT INTO team_member_permissions (team_id, user_id, permission, environments)
SELECT team_id, user_id, 'app:network_policies', environments FROM team_member_permissions WHERE permission = 'app:write'
ON CONFLICT DO NOTHING;
UPDATE teams SET default_permissions = array_append(default_permissions, 'app:network_policies')
WHERE 'app:write' = ANY (default_permissions) AND NOT 'app:network_policies' = ANY (default_permissions);
ALTER TABLE workload_status DROP COLUMN volumes;
