-- +goose Up

-- A cluster runs every environment and every project, or only some. Environments are
-- limited by name; a PR environment counts as the environment it was made from.
-- prod is the exception: it runs only on clusters that name it, so "every environment"
-- means every one but prod unless environments also holds prod. This replaces the
-- production flag: a production cluster is one limited to prod.
ALTER TABLE clusters
  ADD COLUMN all_environments boolean NOT NULL DEFAULT true,
  ADD COLUMN environments     text[]  NOT NULL DEFAULT '{}',
  ADD COLUMN all_projects     boolean NOT NULL DEFAULT true;

CREATE TABLE cluster_projects (
  cluster_id uuid NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
  project_id uuid NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
  PRIMARY KEY (cluster_id, project_id)
);

GRANT SELECT, INSERT, UPDATE, DELETE ON cluster_projects TO aduana_app;

-- Production clusters run prod. Environments placed before the production flag existed
-- keep their place: their names join the list, so nothing that runs today breaks.
UPDATE clusters c SET all_environments = false, environments = ARRAY(
  SELECT n FROM (
    SELECT 'prod' AS n
    UNION
    SELECT COALESCE(b.name, e.name)
    FROM environments e
    LEFT JOIN pr_environments p ON p.environment_id = e.id
    LEFT JOIN environments b ON b.id = p.base_environment_id
    WHERE e.cluster_id = c.id
  ) names ORDER BY n
)
WHERE c.production;

-- The same for prod environments on clusters that aren't production clusters.
UPDATE clusters c SET environments = '{prod}'
WHERE NOT c.production AND EXISTS (SELECT 1 FROM environments e WHERE e.cluster_id = c.id AND e.name = 'prod');

ALTER TABLE clusters DROP COLUMN production;

-- +goose Down
ALTER TABLE clusters ADD COLUMN production boolean NOT NULL DEFAULT false;
UPDATE clusters SET production = NOT all_environments AND 'prod' = ANY (environments);
DROP TABLE cluster_projects;
ALTER TABLE clusters DROP COLUMN all_environments, DROP COLUMN environments, DROP COLUMN all_projects;
