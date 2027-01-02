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

-- name: CountStorageProblems :many
-- The volumes and buckets of each cluster that have each problem, and the names of two of them.
SELECT problem::text AS problem, cluster_id, count(*) AS problems,
       ((array_agg(name ORDER BY since, resource_id))[1:2])::text[] AS examples
FROM storage_problems
GROUP BY problem, cluster_id;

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
