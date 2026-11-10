-- +goose Up

-- Projects a person starred, so they come first on the projects page.
CREATE TABLE project_favorites (
  user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  project_id uuid NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, project_id)
);
GRANT SELECT, INSERT, DELETE ON project_favorites TO aduana_app;

-- +goose Down
DROP TABLE project_favorites;
