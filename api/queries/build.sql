-- name: CreateBuild :one
-- created_at is when the build was requested, and (created_at, id) orders a resource's builds from
-- oldest to newest. requested_at is set for a commit Loco learned of before this transaction.
INSERT INTO builds (id, resource_id, status, source_type, source_key, source_size, dockerfile_path, context, image_repository,
                    requested_by_audit_id, git_commit, git_branch, git_commit_message, git_repository, platform,
                    origin_environment_id, traceparent, created_at)
VALUES ($1, $2, 'awaiting_upload', $3, $4, $5, $6, $7, $8, $9,
        sqlc.narg(git_commit), sqlc.narg(git_branch), sqlc.narg(git_commit_message), sqlc.narg(git_repository),
        sqlc.arg(platform), sqlc.narg(origin_environment_id), sqlc.narg(traceparent),
        COALESCE(sqlc.narg(requested_at)::timestamptz, NOW()))
RETURNING *;

-- name: GetBuildByID :one
SELECT * FROM builds WHERE id = $1;

-- name: ListBuildsForResource :many
SELECT * FROM builds b
WHERE b.resource_id = $1
  AND (sqlc.narg(origin_environment_id)::uuid IS NULL
       OR b.origin_environment_id = sqlc.narg(origin_environment_id))
  AND (COALESCE(cardinality(sqlc.arg('statuses')::text[]), 0) = 0 OR b.status::text = ANY(sqlc.arg('statuses')::text[]))
  AND (sqlc.narg('page_token')::text IS NULL
       OR (b.created_at, b.id) < (
         sqlc.narg('page_created_at')::timestamptz,
         sqlc.narg('page_token')::uuid
       ))
ORDER BY b.created_at DESC, b.id DESC
LIMIT $2;

-- name: CountBuildsForResource :one
SELECT COUNT(*) FROM (
  SELECT 1 FROM builds b
  WHERE b.resource_id = $1
    AND (sqlc.narg(origin_environment_id)::uuid IS NULL
         OR b.origin_environment_id = sqlc.narg(origin_environment_id))
    AND (COALESCE(cardinality(sqlc.arg('statuses')::text[]), 0) = 0 OR b.status::text = ANY(sqlc.arg('statuses')::text[]))
  LIMIT $2
) capped;

-- name: ListEnvironmentBuilds :many
-- The builds started for one environment of the workspace, of the resources the caller can read.
-- A workspace grant compares the parameter, so the planner resolves it and walks the environment's index.
SELECT b.* FROM builds b
JOIN resources r ON r.id = b.resource_id
JOIN workspaces w ON w.id = r.workspace_id
WHERE r.workspace_id = sqlc.arg('workspace_id')
  AND b.origin_environment_id = sqlc.arg('environment_id')::uuid
  AND (sqlc.arg('system_read')::bool
       OR w.org_id = ANY(sqlc.arg('organization_ids')::uuid[])
       OR sqlc.arg('workspace_id')::uuid = ANY(sqlc.arg('workspace_ids')::uuid[])
       OR r.id = ANY(sqlc.arg('resource_ids')::uuid[]))
  AND (COALESCE(cardinality(sqlc.arg('filter_resource_ids')::uuid[]), 0) = 0 OR b.resource_id = ANY(sqlc.arg('filter_resource_ids')::uuid[]))
  AND (COALESCE(cardinality(sqlc.arg('statuses')::text[]), 0) = 0 OR b.status::text = ANY(sqlc.arg('statuses')::text[]))
  AND (sqlc.narg('page_token')::text IS NULL
       OR (b.created_at, b.id) < (
         sqlc.narg('page_created_at')::timestamptz,
         sqlc.narg('page_token')::uuid
       ))
ORDER BY b.created_at DESC, b.id DESC
LIMIT sqlc.arg('page_size');

-- name: CountEnvironmentBuilds :one
SELECT COUNT(*) FROM (
  SELECT 1 FROM builds b
  JOIN resources r ON r.id = b.resource_id
  JOIN workspaces w ON w.id = r.workspace_id
  WHERE r.workspace_id = sqlc.arg('workspace_id')
    AND b.origin_environment_id = sqlc.arg('environment_id')::uuid
    AND (sqlc.arg('system_read')::bool
         OR w.org_id = ANY(sqlc.arg('organization_ids')::uuid[])
         OR sqlc.arg('workspace_id')::uuid = ANY(sqlc.arg('workspace_ids')::uuid[])
         OR r.id = ANY(sqlc.arg('resource_ids')::uuid[]))
    AND (COALESCE(cardinality(sqlc.arg('filter_resource_ids')::uuid[]), 0) = 0 OR b.resource_id = ANY(sqlc.arg('filter_resource_ids')::uuid[]))
    AND (COALESCE(cardinality(sqlc.arg('statuses')::text[]), 0) = 0 OR b.status::text = ANY(sqlc.arg('statuses')::text[]))
  LIMIT sqlc.arg('row_limit')
) capped;

-- name: CancelOlderActiveBuilds :many
-- Cancels the resource's unfinished builds from the same origin environment requested before the
-- given one. Each canceled build names a new audit record ID, which the caller records.
UPDATE builds
SET status = 'canceled',
    message = sqlc.arg(message),
    finished_at = NOW(),
    canceled_by_audit_id = uuidv7()
WHERE resource_id = sqlc.arg(resource_id)
  AND origin_environment_id IS NOT DISTINCT FROM sqlc.narg(origin_environment_id)
  AND (created_at, id) < (sqlc.arg(created_at)::timestamptz, sqlc.arg(id)::uuid)
  AND status IN ('awaiting_upload', 'queued', 'running')
RETURNING id, cluster_id, source_key, canceled_by_audit_id::uuid AS canceled_by_audit_id, origin_environment_id;

-- name: CancelOrgActiveBuilds :many
UPDATE builds
SET status = 'canceled',
    message = sqlc.arg(message),
    finished_at = NOW(),
    canceled_by_audit_id = sqlc.arg(canceled_by_audit_id)::uuid
FROM resources r
JOIN workspaces w ON w.id = r.workspace_id
WHERE builds.resource_id = r.id
  AND w.org_id = sqlc.arg(org_id)
  AND builds.status IN ('awaiting_upload', 'queued', 'running')
RETURNING builds.id, builds.cluster_id;

-- name: SetDownloadedBuildSource :execrows
-- Records the source a GitHub build downloaded while the build still waits for it.
UPDATE builds
SET source_size = sqlc.arg(source_size),
    dockerfile_path = sqlc.narg(dockerfile_path)
WHERE id = sqlc.arg(id)
  AND status = 'awaiting_upload';

-- name: GetNewerBuild :one
-- A build of the resource from the same origin environment requested after the given one that can
-- still deploy: not a failed or canceled one, and an upload once its source arrived.
SELECT id FROM builds
WHERE resource_id = sqlc.arg(resource_id)
  AND origin_environment_id IS NOT DISTINCT FROM sqlc.narg(origin_environment_id)
  AND (created_at, id) > (sqlc.arg(created_at)::timestamptz, sqlc.arg(id)::uuid)
  AND (status IN ('queued', 'running', 'succeeded') OR (status = 'awaiting_upload' AND source_type = 'github'))
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: HasBuildRequestedSince :one
-- Whether the environment has a build of the resource requested at or after the time, an upload once
-- its source arrived. A failed or canceled build counts: a push skipped for a newer build stays skipped.
SELECT EXISTS (
  SELECT 1 FROM builds
  WHERE resource_id = sqlc.arg(resource_id)
    AND origin_environment_id = sqlc.arg(environment_id)::uuid
    AND created_at >= sqlc.arg(since)::timestamptz
    AND NOT (source_type = 'upload' AND status = 'awaiting_upload')
);

-- name: HasOtherVersionDeployedSince :one
-- Whether someone chose the resource's version in the environment at or after the time: by a rollback,
-- or by a redeploy or an image that differs from the version deployed last before it.
WITH before AS (
  SELECT build_id, image_repository, image_digest FROM deployment_requests
  WHERE resource_id = sqlc.arg(resource_id)
    AND environment_id = sqlc.arg(environment_id)::uuid
    AND created_at < sqlc.arg(since)::timestamptz
  ORDER BY created_at DESC, id DESC
  LIMIT 1
)
SELECT EXISTS (
  SELECT 1 FROM deployment_requests d
  LEFT JOIN before ON true
  WHERE d.resource_id = sqlc.arg(resource_id)
    AND d.environment_id = sqlc.arg(environment_id)::uuid
    AND d.created_at >= sqlc.arg(since)::timestamptz
    AND (d.trigger = 'rollback' OR (
      (d.trigger = 'redeploy' OR d.build_id IS NULL)
      AND COALESCE(d.build_id::text, d.image_repository || '@' || d.image_digest) IS DISTINCT FROM
          COALESCE(before.build_id::text, before.image_repository || '@' || before.image_digest)
    ))
);

-- name: FailAwaitingBuild :one
UPDATE builds
SET status = 'failed',
    message = sqlc.arg(message),
    finished_at = NOW()
WHERE id = sqlc.arg(id)
  AND status = 'awaiting_upload'
RETURNING resource_id;

-- name: QueueBuild :execrows
-- Queues the build without a cluster; StartWaitingBuilds gives it one.
UPDATE builds
SET status = 'queued',
    message = sqlc.arg(message)
WHERE id = sqlc.arg(id)
  AND status = 'awaiting_upload';

-- name: LockOrgBuilds :exec
-- Orders the transactions that start an organization's builds.
SELECT pg_advisory_xact_lock(sqlc.arg(class)::int, hashtext(sqlc.arg(org_id)::uuid::text));

-- name: CountOrgStartedBuilds :one
-- The organization's unfinished builds a cluster holds. A removed or silent cluster holds none.
SELECT COUNT(*) FROM builds b
JOIN resources r ON r.id = b.resource_id
JOIN workspaces w ON w.id = r.workspace_id
JOIN clusters c ON c.id = b.cluster_id
JOIN cluster_heartbeats h ON h.cluster_id = c.id
WHERE w.org_id = sqlc.arg(org_id)
  AND b.status IN ('queued', 'running')
  AND cluster_is_serving(true, c.removed_at, h.last_heartbeat, sqlc.arg(silent_after_seconds)::float8);

-- name: ListOrgsWithBuildsToStart :many
-- The organizations with room and a startable build; counts as CountOrgStartedBuilds does, update them together.
WITH waiting AS MATERIALIZED (
    SELECT DISTINCT w.org_id FROM builds b
    JOIN resources r ON r.id = b.resource_id
    JOIN workspaces w ON w.id = r.workspace_id
    WHERE b.status = 'queued'
      AND b.cluster_id IS NULL
      AND EXISTS (
        SELECT 1 FROM clusters c
        JOIN cluster_heartbeats h ON h.cluster_id = c.id
        WHERE cluster_is_eligible(c.is_active, c.removed_at, h.health_status, h.last_heartbeat, sqlc.arg(silent_after_seconds)::float8)
          AND c.role IN ('builds', 'all')
          AND b.platform = ANY(c.platforms)
    )
)
SELECT waiting.org_id FROM waiting
LEFT JOIN org_limit_overrides o ON o.org_id = waiting.org_id
WHERE (
    SELECT COUNT(*) FROM builds b
    JOIN resources r ON r.id = b.resource_id
    JOIN workspaces w ON w.id = r.workspace_id
    JOIN clusters c ON c.id = b.cluster_id
    JOIN cluster_heartbeats h ON h.cluster_id = c.id
    WHERE w.org_id = waiting.org_id
      AND b.status IN ('queued', 'running')
      AND cluster_is_serving(true, c.removed_at, h.last_heartbeat, sqlc.arg(silent_after_seconds)::float8)
) < COALESCE(o.concurrent_builds_per_org, sqlc.arg(default_limit)::int)
ORDER BY random();

-- name: StartWaitingBuilds :many
-- Gives the organization's oldest waiting builds a cluster, or only_id alone when it is among them.
WITH next AS (
    SELECT b.id, target.id AS cluster_id FROM builds b
    JOIN resources r ON r.id = b.resource_id
    JOIN workspaces w ON w.id = r.workspace_id
    CROSS JOIN LATERAL (
        SELECT c.id FROM clusters c
        JOIN cluster_heartbeats h ON h.cluster_id = c.id
        WHERE cluster_is_eligible(c.is_active, c.removed_at, h.health_status, h.last_heartbeat, sqlc.arg(silent_after_seconds)::float8)
          AND c.role IN ('builds', 'all')
          AND b.platform = ANY(c.platforms)
        ORDER BY c.created_at, c.id
        LIMIT 1
        FOR SHARE OF c
    ) target
    WHERE w.org_id = sqlc.arg(org_id)
      AND b.status = 'queued'
      AND b.cluster_id IS NULL
    ORDER BY b.created_at, b.id
    LIMIT sqlc.arg(max_builds)
    FOR UPDATE OF b
)
UPDATE builds
SET cluster_id = next.cluster_id,
    message = sqlc.arg(message)
FROM next
WHERE builds.id = next.id
  AND (sqlc.narg(only_id)::uuid IS NULL OR builds.id = sqlc.narg(only_id))
RETURNING builds.id, builds.resource_id, builds.origin_environment_id, next.cluster_id::uuid AS cluster_id;

-- name: ExplainWaitingBuilds :exec
-- Records what each waiting build, or only_id alone, waits for: its turn, or a cluster when its platform has none.
UPDATE builds
SET message = waiting.message
FROM (
    SELECT b.id, CASE WHEN EXISTS (
        SELECT 1 FROM clusters c
        JOIN cluster_heartbeats h ON h.cluster_id = c.id
        WHERE cluster_is_eligible(c.is_active, c.removed_at, h.health_status, h.last_heartbeat, sqlc.arg(silent_after_seconds)::float8)
          AND c.role IN ('builds', 'all')
          AND b.platform = ANY(c.platforms)
    ) THEN format(sqlc.arg(turn_message)::text, CASE COALESCE(o.concurrent_builds_per_org, sqlc.arg(default_limit)::int)
        WHEN 1 THEN '1 build' ELSE COALESCE(o.concurrent_builds_per_org, sqlc.arg(default_limit)::int) || ' builds' END)
      ELSE sqlc.arg(cluster_message)::text END AS message
    FROM builds b
    JOIN resources r ON r.id = b.resource_id
    JOIN workspaces w ON w.id = r.workspace_id
    LEFT JOIN org_limit_overrides o ON o.org_id = w.org_id
    WHERE b.status = 'queued'
      AND b.cluster_id IS NULL
      AND (sqlc.narg(only_id)::uuid IS NULL OR b.id = sqlc.narg(only_id))
) waiting
WHERE builds.id = waiting.id
  AND builds.status = 'queued'
  AND builds.cluster_id IS NULL
  AND builds.message <> waiting.message;

-- name: CancelBuild :one
UPDATE builds
SET status = 'canceled',
    message = sqlc.arg(message),
    finished_at = NOW(),
    canceled_by_audit_id = sqlc.arg(canceled_by_audit_id)::uuid
WHERE id = sqlc.arg(id)
  AND status IN ('awaiting_upload', 'queued', 'running')
RETURNING id, cluster_id, source_key, origin_environment_id;

-- name: GetBuildEventContext :one
SELECT b.origin_environment_id, r.name AS resource_name
FROM builds b
JOIN resources r ON r.id = b.resource_id
WHERE b.id = $1;

-- name: GetBuildCluster :one
SELECT id FROM clusters JOIN cluster_heartbeats ON cluster_id = id
WHERE cluster_is_eligible(is_active, removed_at, health_status, last_heartbeat, sqlc.arg(silent_after_seconds)::float8)
  AND role IN ('builds', 'all')
  AND sqlc.arg(platform)::text = ANY(platforms)
ORDER BY created_at, id
LIMIT 1;

-- name: ListQueuedClusterBuilds :many
SELECT b.id,
       b.resource_id,
       r.workspace_id,
       w.org_id,
       b.source_key,
       b.dockerfile_path,
       b.context,
       b.image_repository,
       b.platform,
       COALESCE(b.traceparent, '')::text AS traceparent,
       COALESCE((
         SELECT p.image_repository || '@' || p.cache_digest
         FROM builds p
         WHERE p.resource_id = b.resource_id
           AND p.status = 'succeeded'
           AND p.cache_digest IS NOT NULL
           AND p.image_deletion_started_at IS NULL
           AND p.image_repository = b.image_repository
           AND p.platform = b.platform
         ORDER BY p.finished_at DESC, p.id DESC
         LIMIT 1
       ), '')::text AS cache_ref
FROM builds b
JOIN resources r ON r.id = b.resource_id
JOIN workspaces w ON w.id = r.workspace_id
WHERE b.cluster_id = $1 AND b.status = 'queued'
ORDER BY b.created_at, b.id;

-- name: ListBuildStatesByIDs :many
SELECT id, cluster_id, status FROM builds
WHERE id = ANY(sqlc.arg(ids)::uuid[]);

-- name: MarkBuildRunning :execrows
UPDATE builds
SET status = 'running',
    started_at = COALESCE(started_at, NOW()),
    message = sqlc.arg(message)
WHERE id = sqlc.arg(id)
  AND cluster_id = sqlc.arg(cluster_id)
  AND status IN ('queued', 'running');

-- name: UpdateQueuedBuildMessage :execrows
UPDATE builds
SET message = sqlc.arg(message)
WHERE id = sqlc.arg(id)
  AND cluster_id = sqlc.arg(cluster_id)
  AND status = 'queued';

-- name: FinishBuild :one
UPDATE builds
SET status = sqlc.arg(status),
    image_digest = sqlc.narg(image_digest),
    cache_digest = sqlc.narg(cache_digest),
    start_command = sqlc.narg(start_command),
    message = sqlc.arg(message),
    finished_at = NOW()
WHERE id = sqlc.arg(id)
  AND cluster_id = sqlc.arg(cluster_id)
  AND status IN ('queued', 'running')
RETURNING id, source_key, resource_id;

-- name: FailClusterBuilds :many
-- Locks each build's resource before the build, in resource id order.
WITH locked AS MATERIALIZED (
  SELECT r.id FROM resources r
  WHERE r.id IN (
    SELECT b.resource_id FROM builds b
    WHERE b.cluster_id = sqlc.arg(cluster_id)
      AND b.status = sqlc.arg(previous_status)
      AND NOT (b.id = ANY(sqlc.arg(held)::uuid[]))
  )
  ORDER BY r.id
  FOR UPDATE
)
UPDATE builds
SET status = 'failed',
    message = sqlc.arg(message),
    finished_at = NOW()
WHERE builds.cluster_id = sqlc.arg(cluster_id)
  AND builds.status = sqlc.arg(previous_status)
  AND NOT (builds.id = ANY(sqlc.arg(held)::uuid[]))
  AND builds.resource_id IN (SELECT id FROM locked)
RETURNING id, source_key, resource_id;

-- name: ExpireAwaitingUploadBuilds :many
-- Locks each build's resource before the build, in resource id order. A build's wait starts when it
-- is recorded, which its ID holds; created_at, when it was requested, is never later and has the index.
WITH expired AS MATERIALIZED (
  SELECT e.id, e.resource_id FROM builds e
  WHERE e.status = 'awaiting_upload'
    AND e.created_at < sqlc.arg(recorded_before)
    AND uuid_extract_timestamp(e.id) < sqlc.arg(recorded_before)
  ORDER BY e.created_at, e.id
  LIMIT sqlc.arg(max_builds)
), locked AS MATERIALIZED (
  SELECT r.id FROM resources r
  WHERE r.id IN (SELECT resource_id FROM expired)
  ORDER BY r.id
  FOR UPDATE
)
UPDATE builds
SET status = 'failed',
    message = CASE WHEN source_type = 'github' THEN sqlc.arg(download_message) ELSE sqlc.arg(message) END,
    finished_at = NOW()
WHERE id IN (SELECT id FROM expired)
  AND resource_id IN (SELECT id FROM locked)
  AND status = 'awaiting_upload'
RETURNING id, resource_id, source_type;

-- name: ListUndeletedBuildSources :many
SELECT id, source_key FROM builds
WHERE source_deleted_at IS NULL
  AND status IN ('succeeded', 'failed', 'canceled')
ORDER BY finished_at, id
LIMIT sqlc.arg(max_builds);

-- name: MarkBuildSourceDeleted :exec
UPDATE builds
SET source_deleted_at = NOW()
WHERE id = $1
  AND source_deleted_at IS NULL;

-- name: ListActiveBuildSourceKeys :many
SELECT source_key FROM builds
WHERE source_key = ANY(sqlc.arg(keys)::text[])
  AND status IN ('awaiting_upload', 'queued', 'running');

-- name: ListDeletableBuildImages :many
-- Runtime references protect images; superseded history alone does not keep them.
WITH ranked AS (
  SELECT b.id,
         b.resource_id,
         b.image_repository,
         b.image_digest,
         b.cache_digest,
         b.finished_at,
         b.image_deleted_at,
         b.image_deletion_started_at,
         b.image_deletion_attempted_at,
         row_number() OVER (PARTITION BY b.resource_id ORDER BY b.finished_at DESC, b.id DESC) AS position
  FROM builds b
  WHERE b.status = 'succeeded'
    AND (sqlc.narg(build_id)::uuid IS NULL
         OR b.resource_id = (SELECT o.resource_id FROM builds o WHERE o.id = sqlc.narg(build_id)::uuid))
)
SELECT c.id,
       c.resource_id,
       c.image_repository,
       c.image_digest::text AS image_digest,
       c.cache_digest
FROM ranked c
WHERE c.image_deleted_at IS NULL
  AND (sqlc.narg(build_id)::uuid IS NULL OR c.id = sqlc.narg(build_id)::uuid)
  AND (
    -- Reserved deletions finish without rechecking retention.
    c.image_deletion_started_at IS NOT NULL
    OR (
      -- Unreserved builds must pass all retention checks.
      c.position > sqlc.arg(keep)::int
      AND NOT EXISTS (
        SELECT 1 FROM ranked k
        WHERE k.resource_id = c.resource_id
          AND k.position <= sqlc.arg(keep)::int
          AND (k.image_digest IN (c.image_digest, c.cache_digest)
               OR k.cache_digest IN (c.image_digest, c.cache_digest))
      )
      AND NOT EXISTS (
        SELECT 1 FROM deployment_requests d
        JOIN referenced_deployments used ON used.id = d.id
        WHERE d.resource_id = c.resource_id
          AND d.image_repository = c.image_repository
          AND d.image_digest = c.image_digest
      )
    )
  )
ORDER BY COALESCE(c.image_deletion_attempted_at, c.finished_at), c.id
LIMIT sqlc.arg(max_builds);

-- name: LockBuildImageForDelete :one
SELECT image_deleted_at FROM builds WHERE id = $1 FOR UPDATE;

-- name: LockBuildImageForDeploy :one
SELECT * FROM builds WHERE id = $1 FOR SHARE;

-- name: StartBuildImageDeletion :exec
UPDATE builds
SET image_deletion_started_at = COALESCE(image_deletion_started_at, NOW()),
    image_deletion_attempted_at = NOW()
WHERE id = $1;

-- name: MarkBuildImageDeleted :execrows
UPDATE builds
SET image_deleted_at = NOW()
WHERE id = $1
  AND image_deleted_at IS NULL;

-- name: ListExistingResourceIDs :many
SELECT id FROM resources WHERE id = ANY(sqlc.arg(ids)::uuid[]);

-- name: ListBuildTagStates :many
SELECT id, resource_id, status, finished_at, image_deleted_at FROM builds
WHERE id = ANY(sqlc.arg(ids)::uuid[]);

-- name: LockResourceDigests :exec
SELECT pg_advisory_xact_lock(sqlc.arg(class)::int, hashtext(sqlc.arg(resource_id)::uuid::text));

-- name: LockBuildResourceDigests :exec
SELECT pg_advisory_xact_lock(sqlc.arg(class)::int, hashtext(resource_id::text)) FROM builds
WHERE id = sqlc.arg(build_id);

-- name: IsBuildDigestLive :one
SELECT EXISTS (
  SELECT 1 FROM builds b
  WHERE b.resource_id = sqlc.arg(resource_id)
    AND b.status IN ('awaiting_upload', 'queued', 'running')
) AS building,
EXISTS (
  SELECT 1 FROM builds b
  WHERE b.resource_id = sqlc.arg(resource_id)
    AND b.status = 'succeeded'
    AND b.image_deletion_started_at IS NULL
    AND sqlc.arg(digest)::text IN (b.image_digest, b.cache_digest)
) AS in_use;

-- name: ListLatestSucceededBuildsForResources :many
-- The newest succeeded build of each resource that was built for the environment.
SELECT DISTINCT ON (resource_id) id, resource_id, dockerfile_path, context, source_type, git_repository, git_branch
FROM builds
WHERE resource_id = ANY(sqlc.arg(resource_ids)::uuid[])
  AND origin_environment_id = sqlc.arg(environment_id)
  AND status = 'succeeded'
  AND image_deletion_started_at IS NULL
ORDER BY resource_id, finished_at DESC, id DESC;

-- name: PruneBuildHistory :execrows
-- Deletes the resource's builds past the newest keep once their source and, for a succeeded
-- build, image are gone: the sweepers find what to delete through these rows. The image
-- sweeper treats a failed or canceled build's tags like those of a missing row.
DELETE FROM builds b
WHERE b.id IN (
    SELECT old.id FROM builds old
    WHERE old.resource_id = sqlc.arg(resource_id)
    ORDER BY old.created_at DESC, old.id DESC
    OFFSET sqlc.arg(keep)::int
)
  AND b.status IN ('succeeded', 'failed', 'canceled')
  AND NOT EXISTS (SELECT 1 FROM deployment_requests d WHERE d.build_id = b.id)
  AND b.source_deleted_at IS NOT NULL
  AND (b.status <> 'succeeded' OR b.image_deleted_at IS NOT NULL);

-- name: UpdateBuildStage :exec
UPDATE builds SET stage = $2 WHERE id = $1;

-- name: LockBuildResource :exec
WITH workspace_lock AS MATERIALIZED (
    SELECT w.id FROM workspaces w
    JOIN resources r ON r.workspace_id = w.id
    JOIN builds b ON b.resource_id = r.id
    WHERE b.id = $1
    FOR KEY SHARE OF w
)
SELECT r.id FROM resources r
JOIN workspace_lock w ON w.id = r.workspace_id
JOIN builds b ON b.resource_id = r.id
WHERE b.id = $1 FOR UPDATE OF r;

-- name: LockBuild :one
SELECT * FROM builds WHERE id = $1 FOR UPDATE;

-- name: GetBuildTraceparent :one
SELECT traceparent FROM builds WHERE id = $1;
