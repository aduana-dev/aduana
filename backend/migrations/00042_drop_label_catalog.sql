-- +goose Up
-- Network rules no longer take label selectors, so nothing suggests labels any more.
DROP TABLE cluster_label_catalog;

-- +goose Down
CREATE TABLE cluster_label_catalog (
    cluster_id uuid PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    namespaces jsonb NOT NULL DEFAULT '[]',
    pod_labels jsonb NOT NULL DEFAULT '[]',
    updated_at timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT, INSERT, UPDATE ON cluster_label_catalog TO aduana_app;
