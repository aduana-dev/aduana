-- +goose Up

-- The labels in use on each cluster's namespaces and pods, as its agent last reported
-- them. They're offered as suggestions when people write label selectors.
CREATE TABLE cluster_label_catalog (
  cluster_id  uuid PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
  namespaces  jsonb NOT NULL DEFAULT '[]',
  pod_labels  jsonb NOT NULL DEFAULT '[]',
  updated_at  timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT, INSERT, UPDATE ON cluster_label_catalog TO aduana_app;

-- +goose Down
DROP TABLE cluster_label_catalog;
