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
UPDATE placements SET rollout = sqlc.arg(snapshot), reported_deployment_id = sqlc.arg(deployment_id)
WHERE id = sqlc.arg(id) AND cluster_id = sqlc.arg(cluster_id);

-- name: NotifyDeploymentActivity :exec
SELECT pg_notify('deployment_activity', sqlc.arg(deployment_id)::text);

-- name: ListDeploymentActivity :many
SELECT * FROM deployment_activity WHERE deployment_id = $1 AND seq > sqlc.arg(after_seq)
ORDER BY seq LIMIT sqlc.arg(page_size);
