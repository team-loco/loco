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
-- Every cluster that is not removed, in random order, so that no cluster always waits for the same slow ones.
SELECT id FROM clusters WHERE removed_at IS NULL ORDER BY random();

-- name: CountClusterStorage :exec
-- Stores the volumes, buckets and storage problems of one cluster.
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
INSERT INTO cluster_storage (cluster_id, volumes, volume_gib, buckets, problems, counted_at)
SELECT sqlc.arg(cluster_id), volumes.volumes, volumes.gib, held.buckets,
       COALESCE((SELECT jsonb_agg(to_jsonb(problems)) FROM problems), '[]'), NOW()
FROM volumes, held
ON CONFLICT (cluster_id) DO UPDATE
SET volumes = EXCLUDED.volumes, volume_gib = EXCLUDED.volume_gib, buckets = EXCLUDED.buckets,
    problems = EXCLUDED.problems, counted_at = EXCLUDED.counted_at;

-- name: ListClusterStorage :many
-- The last count of every cluster that is not removed; problems and counted_at are NULL before its first one.
SELECT c.id, s.problems, s.counted_at
FROM clusters c
LEFT JOIN cluster_storage s ON s.cluster_id = c.id
WHERE c.removed_at IS NULL;

-- name: ListClustersWithoutBackups :many
-- The clusters that make no backups and hold a volume with a disk. A volume that is being deleted or belongs to a
-- suspended organization does not count. The LIMIT stops at the first volume of each cluster. PostgreSQL turns
-- an EXISTS into a join that reads every volume.
SELECT c.id
FROM clusters c
CROSS JOIN LATERAL (
    SELECT 1
    FROM placements p
    JOIN resource_environments re ON re.resource_id = p.resource_id AND re.environment_id = p.environment_id
        AND re.volume_delete_after IS NULL
    JOIN workspaces w ON w.id = re.workspace_id
    JOIN organizations o ON o.id = w.org_id AND o.suspended_at IS NULL
    WHERE p.cluster_id = c.id AND NOT p.desired_deleted AND p.volume_size_gib > 0
    LIMIT 1
) used
WHERE NOT c.volume_backups AND c.removed_at IS NULL;
