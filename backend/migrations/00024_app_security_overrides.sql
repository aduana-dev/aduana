-- +goose Up

-- Workload security uses fixed defaults in code. Apps override only their user and group
-- IDs and the read-only root filesystem, which app:write covers.
DELETE FROM group_permissions WHERE permission = 'app:security';

-- +goose Down
INSERT INTO group_permissions (group_id, permission)
SELECT g.id, 'app:security' FROM groups g
WHERE g.name IN ('Platform', 'Admin') AND g.is_system
ON CONFLICT DO NOTHING;
