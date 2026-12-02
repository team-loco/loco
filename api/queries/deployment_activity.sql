-- name: AllocateActivitySeq :one
UPDATE deployment_requests SET activity_seq = activity_seq + sqlc.arg(count)::bigint
WHERE id = sqlc.arg(deployment_id) RETURNING activity_seq;

-- name: InsertDeploymentActivity :exec
INSERT INTO deployment_activity(deployment_id, seq, revision, at, severity, replica_uid, replica_name, message, cluster_id, region)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10);

-- name: GetPlacementObservation :one
SELECT CASE WHEN reported_deployment_id IS NOT NULL THEN rollout ELSE '{}'::jsonb END AS rollout, observed_revision FROM placements
WHERE id = sqlc.arg(id) AND cluster_id = sqlc.arg(cluster_id) FOR UPDATE;

-- name: StorePlacementObservation :exec
-- A report switches attribution only after freezing the outgoing version's last report.
WITH finished_report AS (
    UPDATE deployment_region_results r SET snapshot = p.rollout, revision = sqlc.arg(previous_revision)::bigint
    FROM placements p
    WHERE p.id = sqlc.arg(id) AND p.cluster_id = sqlc.arg(cluster_id)
      AND p.reported_deployment_id = r.deployment_id AND p.cluster_id = r.cluster_id AND p.region = r.region
      AND p.reported_deployment_id IS DISTINCT FROM sqlc.narg(deployment_id)::uuid
      AND r.outcome IN ('deploying','running','degraded','crashed')
)
UPDATE placements SET rollout = sqlc.arg(snapshot), reported_deployment_id = sqlc.narg(deployment_id)
WHERE placements.id = sqlc.arg(id) AND placements.cluster_id = sqlc.arg(cluster_id);

-- name: NotifyDeploymentActivity :exec
SELECT pg_notify('deployment_activity', sqlc.arg(deployment_id)::text);

-- name: ListDeploymentActivity :many
SELECT * FROM deployment_activity WHERE deployment_id = $1 AND seq > sqlc.arg(after_seq)
ORDER BY seq LIMIT sqlc.arg(page_size);
