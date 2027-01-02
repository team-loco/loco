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
-- The volumes and buckets of each cluster that have the problem, and the names of two of them.
SELECT cluster_id, count(*) AS problems, ((array_agg(name ORDER BY since, resource_id))[1:2])::text[] AS examples
FROM storage_problems
WHERE problem = sqlc.arg(problem)::text
GROUP BY cluster_id;

-- name: CountVolumesWithoutBackups :many
-- The volumes with a disk on each cluster that makes no backups.
SELECT c.id AS cluster_id, count(*) AS volumes
FROM clusters c
JOIN placements p ON p.cluster_id = c.id AND NOT p.desired_deleted AND p.volume_size_gib > 0
WHERE NOT c.volume_backups AND c.removed_at IS NULL
GROUP BY c.id;
