-- name: CreateBucket :execrows
-- Inserts nothing when another bucket holds bucket_name.
INSERT INTO buckets (resource_id, environment_id, bucket_name, access_key_id)
VALUES ($1, $2, $3, $4)
ON CONFLICT (bucket_name) DO NOTHING;

-- name: GetBucket :one
SELECT * FROM buckets WHERE resource_id = $1 AND environment_id = $2;

-- name: GetBucketWithDomain :one
-- A bucket with its domain and the hostname of the store that holds it, or '' without one.
SELECT sqlc.embed(b), d.domain,
    COALESCE((
        SELECT h.hostname FROM bucket_hostnames h
        WHERE h.resource_id = b.resource_id AND h.environment_id = b.environment_id
    ), '')::text AS bucket_hostname
FROM buckets b
JOIN resource_domains d ON d.resource_id = b.resource_id AND d.environment_id = b.environment_id
WHERE b.resource_id = $1 AND b.environment_id = $2;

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

-- name: ListEnvironmentBuckets :many
-- The buckets among resource_ids in one environment of the workspace, or in every one without it.
SELECT b.resource_id, b.bucket_name
FROM buckets b
JOIN resources r ON r.id = b.resource_id
WHERE r.workspace_id = sqlc.arg(workspace_id)
  AND (sqlc.narg(environment_id)::uuid IS NULL OR b.environment_id = sqlc.narg(environment_id))
  AND b.resource_id = ANY(sqlc.arg(resource_ids)::uuid[]);

-- name: ListScopeBuckets :many
-- Every bucket in one environment of the workspace, or in every one without it. A bucket's
-- environment is in its resource's workspace, so the environments lead to the buckets by index.
SELECT b.resource_id, b.bucket_name
FROM environments e
JOIN buckets b ON b.environment_id = e.id
WHERE e.workspace_id = sqlc.arg(workspace_id)
  AND (sqlc.narg(environment_id)::uuid IS NULL OR e.id = sqlc.narg(environment_id));

-- name: ListResourceBucketNames :many
SELECT bucket_name FROM buckets WHERE resource_id = ANY(sqlc.arg(resource_ids)::uuid[]);

-- name: ListEnvironmentBucketNames :many
SELECT bucket_name FROM buckets WHERE environment_id = $1;
