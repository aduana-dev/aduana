-- +goose Up

-- NetworkPolicies an agent saw in its cluster that let traffic cross namespaces, including
-- ones aduana didn't write. Each report replaces the cluster's previous snapshot.
CREATE TABLE observed_network_policies (
  cluster_id       uuid NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
  namespace        text NOT NULL,
  name             text NOT NULL,
  namespace_labels jsonb NOT NULL DEFAULT '{}',
  spec             jsonb NOT NULL,
  observed_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (cluster_id, namespace, name)
);
GRANT SELECT, INSERT, DELETE ON observed_network_policies TO aduana_app;

-- +goose Down
DROP TABLE observed_network_policies;
