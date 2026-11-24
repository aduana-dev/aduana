-- name: RecordVolumeUsage :exec
-- Writes a sample for each instance whose usage differs from its last one, and only for an
-- app on the reporting agent's own cluster.
INSERT INTO volume_usage (app_id, instance, used_bytes, capacity_bytes)
SELECT a.id, v.instance, v.used_bytes, v.capacity_bytes
FROM apps a JOIN environments e ON e.id = a.environment_id,
     jsonb_to_recordset(@volumes::jsonb) AS v(instance text, used_bytes bigint, capacity_bytes bigint)
WHERE a.id = @app_id AND e.cluster_id = @cluster_id
  AND NOT EXISTS (
    SELECT 1 FROM (
      SELECT u.used_bytes, u.capacity_bytes FROM volume_usage u
      WHERE u.app_id = a.id AND u.instance = v.instance ORDER BY u.at DESC LIMIT 1
    ) last WHERE last.used_bytes = v.used_bytes AND last.capacity_bytes = v.capacity_bytes);

-- name: VolumeUsageSince :many
-- Samples in the window, and each instance's last sample before it, which holds until the
-- first one inside.
SELECT s.instance, s.at, s.used_bytes, s.capacity_bytes FROM (
  SELECT u.instance, u.at, u.used_bytes, u.capacity_bytes FROM volume_usage u
  WHERE u.app_id = @app_id AND u.at >= @since
  UNION ALL
  (SELECT DISTINCT ON (p.instance) p.instance, p.at, p.used_bytes, p.capacity_bytes FROM volume_usage p
   WHERE p.app_id = @app_id AND p.at < @since
   ORDER BY p.instance, p.at DESC)
) s
ORDER BY s.instance, s.at;

-- name: PruneVolumeUsage :exec
DELETE FROM volume_usage WHERE at < now() - interval '7 days';
