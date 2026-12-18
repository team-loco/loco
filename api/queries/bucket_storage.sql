-- name: SumOrgBucketStorage :many
-- Every organization with a bucket: what its counted buckets store together, the buckets a cluster serves that
-- the count left out, its own bucket storage limit, and what it holds now. A bucket name is unique across
-- every environment, and a bucket lives in one region, so one name is one cluster's bucket.
WITH counted AS (
    SELECT unnest(sqlc.arg(bucket_names)::text[]) AS bucket_name, unnest(sqlc.arg(used_bytes)::bigint[]) AS used_bytes
), buckets_counted AS (
    SELECT w.org_id, b.bucket_name, c.used_bytes,
           c.bucket_name IS NULL AND bucket_served(b.resource_id, b.environment_id) AS uncounted
    FROM buckets b
    JOIN environments e ON e.id = b.environment_id
    JOIN workspaces w ON w.id = e.workspace_id
    LEFT JOIN counted c ON c.bucket_name = b.bucket_name
)
SELECT bc.org_id,
       COALESCE(SUM(bc.used_bytes), 0)::bigint AS used_bytes,
       COALESCE(array_agg(bc.bucket_name) FILTER (WHERE bc.uncounted), '{}')::text[] AS uncounted_names,
       o.bucket_storage_gib,
       s.used_bytes AS stored_bytes,
       COALESCE(s.uncounted_buckets, 0)::int AS stored_uncounted,
       s.uncounted_since,
       COALESCE(s.writes_paused, false)::boolean AS writes_paused
FROM buckets_counted bc
LEFT JOIN org_limit_overrides o ON o.org_id = bc.org_id
LEFT JOIN org_bucket_storage s ON s.org_id = bc.org_id
GROUP BY bc.org_id, o.bucket_storage_gib, s.used_bytes, s.uncounted_buckets, s.uncounted_since, s.writes_paused;

-- name: StoreOrgBucketStorage :exec
-- Records each organization's count, writing only rows that change, and forgets every other organization,
-- which holds no bucket any more.
WITH counted AS (
    SELECT unnest(sqlc.arg(org_ids)::uuid[]) AS org_id, unnest(sqlc.arg(used_bytes)::bigint[]) AS used_bytes,
           unnest(sqlc.arg(uncounted_buckets)::int[]) AS uncounted_buckets
), forgotten AS (
    DELETE FROM org_bucket_storage s WHERE NOT EXISTS (SELECT 1 FROM counted c WHERE c.org_id = s.org_id)
)
INSERT INTO org_bucket_storage (org_id, used_bytes, uncounted_buckets, uncounted_since)
SELECT counted.org_id, counted.used_bytes, counted.uncounted_buckets,
       CASE WHEN counted.uncounted_buckets > 0 THEN NOW() END
FROM counted
ON CONFLICT (org_id) DO UPDATE SET
    used_bytes = EXCLUDED.used_bytes,
    uncounted_buckets = EXCLUDED.uncounted_buckets,
    uncounted_since = CASE WHEN EXCLUDED.uncounted_buckets > 0
        THEN COALESCE(org_bucket_storage.uncounted_since, EXCLUDED.uncounted_since) END
WHERE (org_bucket_storage.used_bytes, org_bucket_storage.uncounted_buckets)
    IS DISTINCT FROM (EXCLUDED.used_bytes, EXCLUDED.uncounted_buckets);

-- name: SetOrgBucketWritesPaused :exec
UPDATE org_bucket_storage SET writes_paused = sqlc.arg(writes_paused) WHERE org_id = sqlc.arg(org_id);

-- name: ReviseOrgBucketPlacements :exec
-- Gives every live placement of the organization's buckets a new revision, so its cluster receives it
-- again with the organization's writes decision, and notifies their clusters.
WITH revised AS (
    UPDATE placements
    SET desired_revision = placements.desired_revision + 1
    FROM resources r
    JOIN workspaces w ON w.id = r.workspace_id
    WHERE placements.resource_id = r.id
      AND w.org_id = $1 AND r.type = 'bucket'
      AND NOT placements.desired_deleted AND placements.desired_spec IS NOT NULL
    RETURNING placements.cluster_id
)
SELECT pg_notify('placements', cluster_id::text) FROM (SELECT DISTINCT cluster_id FROM revised) c;

-- name: GetOrgBucketStorage :one
SELECT used_bytes, uncounted_buckets, uncounted_since, writes_paused FROM org_bucket_storage WHERE org_id = $1;
