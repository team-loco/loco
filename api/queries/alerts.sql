-- name: ListAlerts :many
SELECT * FROM alerts ORDER BY fingerprint;

-- name: ObserveAlert :one
-- Records that an alert's condition holds: a new alert starts pending at now; a known one takes the new value.
INSERT INTO alerts (fingerprint, labels, value, summary, active_at)
VALUES (sqlc.arg(fingerprint), sqlc.arg(labels), sqlc.arg(value), sqlc.arg(summary), sqlc.arg(now))
ON CONFLICT (fingerprint) DO UPDATE SET value = EXCLUDED.value, summary = EXCLUDED.summary, absent_since = NULL
RETURNING *;

-- name: FireAlert :exec
UPDATE alerts SET fired_at = sqlc.arg(now) WHERE fingerprint = sqlc.arg(fingerprint);

-- name: MarkAlertAbsent :exec
UPDATE alerts SET absent_since = sqlc.arg(now) WHERE fingerprint = sqlc.arg(fingerprint);

-- name: DeleteAlert :exec
DELETE FROM alerts WHERE fingerprint = $1;

-- name: ListClustersToCount :many
-- Every cluster that is not removed, those never tried first and then the oldest try first.
SELECT c.id
FROM clusters c
LEFT JOIN cluster_storage s ON s.cluster_id = c.id
WHERE c.removed_at IS NULL
ORDER BY GREATEST(s.counted_at, s.failed_at) NULLS FIRST;

-- name: SaveStorageCountFailure :exec
-- Stores that the count of a cluster failed.
INSERT INTO cluster_storage (cluster_id, failed_at) VALUES (sqlc.arg(cluster_id), NOW())
ON CONFLICT (cluster_id) DO UPDATE SET failed_at = EXCLUDED.failed_at;

-- name: CountClusterStorage :exec
-- Stores the volumes, buckets and storage problems of one cluster. Backups that are off matter only for a volume with
-- a disk that is not being deleted, of an organization that is not suspended.
WITH problems AS (
    SELECT problem, count(*) AS count, (array_agg(name ORDER BY since, resource_id))[1:2] AS examples
    FROM storage_problems WHERE cluster_id = sqlc.arg(cluster_id) GROUP BY problem
), volumes AS (
    SELECT count(*) AS volumes, COALESCE(sum(volume_size_gib), 0) AS gib
    FROM placements
    WHERE cluster_id = sqlc.arg(cluster_id) AND volume_size_gib IS NOT NULL AND NOT desired_deleted
), held AS (
    SELECT count(*) AS buckets
    FROM placements p
    JOIN buckets b ON b.resource_id = p.resource_id AND b.environment_id = p.environment_id
    WHERE p.cluster_id = sqlc.arg(cluster_id) AND NOT p.desired_deleted
)
INSERT INTO cluster_storage (cluster_id, volumes, volume_gib, buckets, backups_off, problems, counted_at)
SELECT c.id, volumes.volumes, volumes.gib, held.buckets,
       NOT c.volume_backups AND EXISTS (
           SELECT 1
           FROM placements p
           JOIN resource_environments re ON re.resource_id = p.resource_id AND re.environment_id = p.environment_id
               AND re.volume_delete_after IS NULL
           JOIN workspaces w ON w.id = re.workspace_id
           JOIN organizations o ON o.id = w.org_id AND o.suspended_at IS NULL
           WHERE p.cluster_id = c.id AND NOT p.desired_deleted AND p.volume_size_gib > 0
       ),
       COALESCE((SELECT jsonb_agg(to_jsonb(problems)) FROM problems), '[]'), NOW()
FROM clusters c, volumes, held
WHERE c.id = sqlc.arg(cluster_id)
ON CONFLICT (cluster_id) DO UPDATE
SET volumes = EXCLUDED.volumes, volume_gib = EXCLUDED.volume_gib, buckets = EXCLUDED.buckets,
    backups_off = EXCLUDED.backups_off, problems = EXCLUDED.problems,
    counted_at = EXCLUDED.counted_at;

-- name: ListClusterStorage :many
-- The last count of every cluster that is not removed, by region and name. Before the first count,
-- counted_at is NULL, problems NULL or empty, and every count 0.
SELECT c.id, c.created_at, c.name, c.region, c.volumes, c.volume_backups, c.object_store, h.silent_since, h.volume_pools,
       COALESCE(s.volumes, 0)::bigint AS volume_count, (COALESCE(s.volume_gib, 0) * 1073741824)::bigint AS volume_bytes,
       COALESCE(s.buckets, 0)::bigint AS bucket_count, COALESCE(s.backups_off, false)::boolean AS backups_off,
       s.problems, s.counted_at
FROM clusters c
LEFT JOIN cluster_heartbeats h ON h.cluster_id = c.id
LEFT JOIN cluster_storage s ON s.cluster_id = c.id
WHERE c.removed_at IS NULL
ORDER BY c.region, c.name, c.id;
