-- name: CreateBucket :exec
INSERT INTO buckets (resource_id, environment_id, bucket_name, volume_size, access_key_id)
VALUES ($1, $2, $3, $4, $5);

-- name: GetBucket :one
SELECT * FROM buckets WHERE resource_id = $1 AND environment_id = $2;

-- name: RotateBucketKeys :one
-- Makes access_key_id the bucket's current key and its current key the previous one, which
-- works until previous_expires_at.
UPDATE buckets
SET previous_access_key_id = buckets.access_key_id,
    previous_expires_at = sqlc.arg(previous_expires_at),
    access_key_id = sqlc.arg(access_key_id),
    keys_created_at = NOW()
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id)
RETURNING *;
