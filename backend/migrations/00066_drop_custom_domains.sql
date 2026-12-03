-- +goose Up
-- Custom domains verified by CNAME never had a screen, so they're gone with their
-- permission. Domains the platform keeps (Administration > Domains) are unchanged.
DROP TABLE custom_domains;
DELETE FROM team_member_permissions WHERE permission = 'domain:custom';
UPDATE teams SET default_permissions = array_remove(default_permissions, 'domain:custom')
WHERE 'domain:custom' = ANY (default_permissions);
UPDATE environment_access SET permissions = array_remove(permissions, 'domain:custom')
WHERE 'domain:custom' = ANY (permissions);

-- +goose Down
CREATE TABLE custom_domains (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  app_id      uuid NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
  cluster_id  uuid NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
  host        text NOT NULL,
  target      text NOT NULL,
  verified_at timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now(),
  UNIQUE (cluster_id, host)
);
GRANT SELECT, INSERT, UPDATE, DELETE ON custom_domains TO aduana_app;
