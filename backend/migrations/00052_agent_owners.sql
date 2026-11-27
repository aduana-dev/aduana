-- +goose Up

-- Which backend replica holds each cluster's agent connection, so the other replicas can
-- forward live logs to it. A row is replaced when the agent reconnects anywhere.
CREATE TABLE agent_owners (
    cluster_id uuid PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    peer_url   text        NOT NULL,
    conn_id    uuid        NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT, INSERT, UPDATE, DELETE ON agent_owners TO aduana_app;

-- +goose Down
DROP TABLE agent_owners;
