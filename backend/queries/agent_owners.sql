-- name: SetAgentOwner :exec
INSERT INTO agent_owners (cluster_id, peer_url, conn_id)
VALUES ($1, $2, $3)
ON CONFLICT (cluster_id) DO UPDATE SET peer_url = EXCLUDED.peer_url, conn_id = EXCLUDED.conn_id, updated_at = now();

-- name: ClearAgentOwner :exec
DELETE FROM agent_owners WHERE cluster_id = $1 AND conn_id = $2;

-- name: GetAgentOwner :one
SELECT peer_url FROM agent_owners WHERE cluster_id = $1;
