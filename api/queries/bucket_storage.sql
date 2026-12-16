-- name: SumOrgBucketStorage :many
-- Every organization with a bucket: what the counted buckets among its buckets store together, how many
-- of its buckets the count left out, its own bucket storage limit and whether its buckets' writes are paused.
WITH counted AS (
    SELECT unnest(sqlc.arg(bucket_names)::text[]) AS bucket_name, unnest(sqlc.arg(used_bytes)::bigint[]) AS used_bytes
)
SELECT w.org_id,
       COALESCE(SUM(c.used_bytes), 0)::bigint AS used_bytes,
       COUNT(*) FILTER (WHERE c.bucket_name IS NULL)::bigint AS uncounted,
       o.bucket_storage_gib,
       COALESCE(s.writes_paused, false)::boolean AS writes_paused
FROM buckets b
JOIN environments e ON e.id = b.environment_id
JOIN workspaces w ON w.id = e.workspace_id
LEFT JOIN counted c ON c.bucket_name = b.bucket_name
LEFT JOIN org_limit_overrides o ON o.org_id = w.org_id
LEFT JOIN org_bucket_storage s ON s.org_id = w.org_id
GROUP BY w.org_id, o.bucket_storage_gib, s.writes_paused;

-- name: StoreOrgBucketStorage :exec
-- Records what each organization's buckets store and forgets every other organization, which holds no
-- bucket any more.
WITH counted AS (
    SELECT unnest(sqlc.arg(org_ids)::uuid[]) AS org_id, unnest(sqlc.arg(used_bytes)::bigint[]) AS used_bytes
), forgotten AS (
    DELETE FROM org_bucket_storage s WHERE NOT EXISTS (SELECT 1 FROM counted c WHERE c.org_id = s.org_id)
)
INSERT INTO org_bucket_storage (org_id, used_bytes, counted_at)
SELECT counted.org_id, counted.used_bytes, NOW() FROM counted
ON CONFLICT (org_id) DO UPDATE SET used_bytes = EXCLUDED.used_bytes, counted_at = EXCLUDED.counted_at;

-- name: SetOrgBucketWritesPaused :exec
UPDATE org_bucket_storage SET writes_paused = sqlc.arg(writes_paused) WHERE org_id = sqlc.arg(org_id);

-- name: ReviseOrgBucketPlacements :many
-- Gives every live placement of the organization's buckets a new revision, so its cluster receives it
-- again with the organization's writes decision.
UPDATE placements
SET desired_revision = placements.desired_revision + 1,
    applied_error = NULL,
    retry_after = NULL,
    apply_attempts = 0,
    apply_failed = false,
    updated_at = NOW()
FROM resources r
JOIN workspaces w ON w.id = r.workspace_id
WHERE placements.resource_id = r.id
  AND w.org_id = $1 AND r.type = 'bucket'
  AND NOT placements.desired_deleted AND placements.desired_spec IS NOT NULL
RETURNING placements.cluster_id;

-- name: GetOrgBucketStorage :one
SELECT used_bytes FROM org_bucket_storage WHERE org_id = $1;
