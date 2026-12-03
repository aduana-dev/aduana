-- +goose Up
-- Platform people may see the Kubernetes objects aduana deploys for an app. Admins hold
-- every global permission already.
UPDATE roles SET permissions = array_append(permissions, 'manifest:read')
WHERE name = 'platform' AND NOT 'manifest:read' = ANY (permissions);

-- +goose Down
UPDATE roles SET permissions = array_remove(permissions, 'manifest:read');
