-- +goose Up
-- Each Analytics page has a permission of its own. Every role keeps the pages it could
-- open before: the four that show the projects a person can see go to every role, and
-- Images and Domains, which show every project, go to roles that manage registries or
-- domains. Admins hold every global permission already.
UPDATE roles SET permissions = permissions || ARRAY(
  SELECT p FROM unnest(ARRAY['analytics:overview', 'analytics:security', 'analytics:advisory', 'analytics:activity']) AS p
  WHERE NOT p = ANY (permissions)
);

UPDATE roles SET permissions = array_append(permissions, 'analytics:images')
WHERE 'registry:manage' = ANY (permissions) AND NOT 'analytics:images' = ANY (permissions);

UPDATE roles SET permissions = array_append(permissions, 'analytics:domains')
WHERE 'domain:manage' = ANY (permissions) AND NOT 'analytics:domains' = ANY (permissions);

-- +goose Down
UPDATE roles SET permissions = array_remove(array_remove(array_remove(array_remove(array_remove(array_remove(permissions,
  'analytics:overview'), 'analytics:security'), 'analytics:advisory'), 'analytics:activity'), 'analytics:images'), 'analytics:domains');
