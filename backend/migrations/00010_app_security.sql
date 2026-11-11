-- +goose Up

-- Security and network policy settings each have their own permission. Developers can
-- open network paths such as egress, but only Platform and Admin change workload security.
INSERT INTO group_permissions (group_id, permission)
SELECT g.id, p FROM groups g, unnest(ARRAY['app:security', 'app:network_policies']) AS p
WHERE g.name IN ('Platform', 'Admin') AND g.is_system
ON CONFLICT DO NOTHING;

INSERT INTO group_permissions (group_id, permission)
SELECT g.id, 'app:network_policies' FROM groups g WHERE g.name = 'Developer' AND g.is_system
ON CONFLICT DO NOTHING;

-- +goose Down
DELETE FROM group_permissions WHERE permission IN ('app:security', 'app:network_policies');
