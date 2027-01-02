-- name: UpsertPlacement :one
INSERT INTO placements (resource_id, cluster_id, region, deployment_id, desired_spec, environment_id, secret_env, placed_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, clock_timestamp())
ON CONFLICT (resource_id, environment_id, cluster_id) DO UPDATE
SET region = EXCLUDED.region,
    status = COALESCE((SELECT outcome FROM deployment_region_results r
        WHERE r.deployment_id = EXCLUDED.deployment_id AND r.region = EXCLUDED.region),'deploying'),
    deployed = COALESCE((SELECT deployed FROM deployment_region_results r
        WHERE r.deployment_id = EXCLUDED.deployment_id AND r.region = EXCLUDED.region),false),
    started_at = (SELECT started_at FROM deployment_region_results r
        WHERE r.deployment_id = EXCLUDED.deployment_id AND r.region = EXCLUDED.region),
    completed_at = NULL, placed_at = clock_timestamp(), pending_deployment_id = NULL,
    deployment_id = EXCLUDED.deployment_id,
    desired_spec = CASE WHEN placements.restarted_at IS NULL THEN EXCLUDED.desired_spec
        ELSE jsonb_set(EXCLUDED.desired_spec, '{app_spec,restartedAt}',
            to_jsonb(sqlc.arg(restart_time)::text)) END,
    secret_env = EXCLUDED.secret_env,
    -- A volume created again while its deletion is under way gets a new disk.
    volume_backup_requested_at = CASE WHEN NOT placements.desired_deleted THEN placements.volume_backup_requested_at END,
    volume_disk_since = CASE WHEN NOT placements.desired_deleted THEN placements.volume_disk_since END,
    volume_size_gib = CASE WHEN NOT placements.desired_deleted THEN placements.volume_size_gib END,
    backup_failing_since = CASE WHEN NOT placements.desired_deleted THEN placements.backup_failing_since END,
    last_daily_backup_at = CASE WHEN NOT placements.desired_deleted THEN placements.last_daily_backup_at END,
    desired_deleted = false,
    desired_revision = placements.desired_revision + 1,
    applied_error = NULL,
    retry_after = NULL,
    apply_attempts = 0,
    apply_failed = false,
    updated_at = NOW()
RETURNING id, desired_revision;

-- name: MarkPlacementDeleted :many
UPDATE placements
SET desired_deleted = true,
    desired_spec = NULL,
    pending_deployment_id = NULL,
    desired_revision = desired_revision + CASE WHEN desired_deleted THEN 0 ELSE 1 END,
    applied_error = NULL,
    retry_after = NULL,
    apply_attempts = 0,
    apply_failed = false,
    updated_at = NOW()
WHERE resource_id = $1 AND environment_id = $2 AND cluster_id = $3 AND (NOT desired_deleted OR pending_deployment_id IS NOT NULL)
RETURNING id, cluster_id, desired_revision;

-- name: MarkResourcePlacementsDeleted :many
UPDATE placements
SET desired_deleted = true,
    desired_spec = NULL,
    pending_deployment_id = NULL,
    desired_revision = desired_revision + CASE WHEN desired_deleted THEN 0 ELSE 1 END,
    applied_error = NULL,
    retry_after = NULL,
    apply_attempts = 0,
    apply_failed = false,
    updated_at = NOW()
WHERE resource_id = $1 AND (NOT desired_deleted OR pending_deployment_id IS NOT NULL)
RETURNING id, cluster_id, desired_revision;

-- name: GetResourceEnvironmentPlacement :one
SELECT * FROM placements
WHERE resource_id = $1 AND environment_id = $2 AND cluster_id = $3;

-- name: ListPendingPlacements :many
SELECT id, desired_revision FROM placements
WHERE cluster_id = $1 AND applied_revision < desired_revision
  AND NOT apply_failed AND (desired_deleted OR desired_spec IS NOT NULL)
  AND (retry_after IS NULL OR retry_after <= NOW())
ORDER BY updated_at, id;

-- name: NextPlacementRetry :one
SELECT CEIL(EXTRACT(EPOCH FROM retry_after - NOW()) * 1000)::bigint AS wait_ms
FROM placements
WHERE cluster_id = $1 AND applied_revision < desired_revision
  AND NOT apply_failed AND (desired_deleted OR desired_spec IS NOT NULL)
  AND retry_after > NOW()
ORDER BY retry_after
LIMIT 1;

-- name: ListClusterPlacementRevisions :many
SELECT p.id, p.desired_revision, p.desired_deleted, p.applied_revision, p.apply_failed, p.saved_status,
       (p.apply_failed OR COALESCE(p.retry_after > NOW(), false))::boolean AS send_held,
       (o.suspended_at IS NOT NULL)::boolean AS suspended
FROM placements p
LEFT JOIN resources r ON r.id = p.resource_id
LEFT JOIN workspaces w ON w.id = r.workspace_id
LEFT JOIN organizations o ON o.id = w.org_id
WHERE p.cluster_id = $1 AND (p.desired_deleted OR p.desired_spec IS NOT NULL);

-- name: ListPlacementsByIDs :many
SELECT sqlc.embed(placements),
       resource_suspended(placements.resource_id)::boolean AS suspended,
       EXISTS (
           SELECT 1 FROM resources r
           JOIN workspaces w ON w.id = r.workspace_id
           JOIN org_bucket_storage s ON s.org_id = w.org_id
           WHERE r.id = placements.resource_id AND r.type = 'bucket' AND s.writes_paused
       )::boolean AS org_storage_full,
       EXISTS (
           SELECT 1 FROM volume_backups b
           WHERE b.resource_id = placements.resource_id AND b.environment_id = placements.environment_id
       )::boolean AS volume_reported,
       COALESCE((SELECT d.traceparent FROM deployments d WHERE d.id = placements.deployment_id), '')::text
         AS traceparent
FROM placements
WHERE cluster_id = $1 AND id = ANY(sqlc.arg(ids)::uuid[])
  AND NOT apply_failed AND (desired_deleted OR desired_spec IS NOT NULL)
  AND (retry_after IS NULL OR retry_after <= NOW());

-- name: MarkPlacementApplied :exec
UPDATE placements
SET applied_revision = desired_revision,
    applied_error = NULL,
    retry_after = NULL,
    apply_attempts = 0,
    apply_failed = false,
    updated_at = NOW()
WHERE id = $1 AND cluster_id = $2 AND desired_revision = $3 AND NOT desired_deleted;

-- name: SetPlacementApplyError :one
WITH policy AS (
    SELECT p.id,
           p.apply_attempts + CASE WHEN sqlc.arg(retrying)::boolean THEN 0 ELSE 1 END AS attempts,
           sqlc.arg(max_attempts)::int AS max_attempts,
           sqlc.arg(retry_delay_seconds)::int * INTERVAL '1 second' AS retry_delay
    FROM placements p
    WHERE p.id = sqlc.arg(id) AND p.cluster_id = sqlc.arg(cluster_id) AND p.desired_revision = sqlc.arg(desired_revision)
)
UPDATE placements
SET applied_error = sqlc.arg(applied_error),
    apply_attempts = policy.attempts,
    apply_failed = policy.attempts >= policy.max_attempts,
    -- A problem that is there already keeps its start.
    problem_since = CASE WHEN policy.attempts >= policy.max_attempts AND NOT placements.apply_failed
        AND placements.problem_reason = '' THEN NOW() ELSE placements.problem_since END,
    retry_after = CASE WHEN sqlc.arg(retrying)::boolean OR policy.attempts >= policy.max_attempts THEN NULL
        ELSE NOW() + policy.retry_delay END,
    -- A healthy status that is sent again moves a region that failed here back to running.
    saved_status = NULL,
    updated_at = NOW()
FROM policy
WHERE placements.id = policy.id
RETURNING placements.deployment_id, placements.desired_deleted, placements.apply_failed,
          resource_suspended(placements.resource_id)::boolean AS suspended;

-- name: DeleteAppliedPlacement :one
WITH retained AS (
    UPDATE placements p SET deployment_id = NULL, reported_deployment_id = NULL, rollout = '{}',
        ready_replicas = 0, observed_revision = 0, applied_revision = desired_revision, desired_deleted = false,
        region_transition_to = '', region_transition_at = NULL, status_updated_at = NULL, problem_reason = '',
        restarted_at = NULL, job_next_run_at = NULL, job_held_deployment_ids = '{}',
        status = 'deploying', deployed = false, placed_at = NULL, started_at = NULL, completed_at = NULL,
        created_at = NOW()
    WHERE p.id = sqlc.arg(id) AND p.cluster_id = sqlc.arg(cluster_id) AND p.desired_revision = sqlc.arg(desired_revision)
      AND p.desired_deleted AND p.pending_deployment_id IS NOT NULL RETURNING p.id
), removed AS (
    DELETE FROM placements p WHERE p.id = sqlc.arg(id) AND p.cluster_id = sqlc.arg(cluster_id)
      AND p.desired_revision = sqlc.arg(desired_revision) AND p.desired_deleted AND p.pending_deployment_id IS NULL
    RETURNING p.id
)
SELECT (SELECT count(*) FROM retained) + (SELECT count(*) FROM removed)::bigint;

-- name: AdvancePlacementPastRevision :one
UPDATE placements
SET desired_revision = sqlc.arg(observed_revision)::bigint + 1,
    applied_error = NULL,
    retry_after = NULL,
    apply_attempts = 0,
    apply_failed = false,
    updated_at = NOW()
WHERE id = sqlc.arg(id)
  AND cluster_id = sqlc.arg(cluster_id)
  AND desired_revision = sqlc.arg(expected_revision)
  AND sqlc.arg(observed_revision)::bigint >= desired_revision
RETURNING desired_revision;

-- name: UpdatePlacementStatus :one
WITH previous AS MATERIALIZED (
    SELECT p.id, p.observed_revision,
           CASE WHEN p.reported_deployment_id IS NOT NULL THEN p.rollout ELSE '{}'::jsonb END AS rollout,
           NOT p.desired_deleted AND NOT resource_suspended(p.resource_id) AS accepts_reports,
           sqlc.arg(observed_revision)::bigint BETWEEN p.observed_revision AND p.desired_revision AS revision_in_range,
           (sqlc.arg(observed_revision)::bigint <> p.observed_revision
            OR p.reported_deployment_id IS NULL
            OR p.reported_deployment_id = COALESCE(sqlc.narg(reported_deployment_id)::uuid,p.deployment_id)) AS same_attribution
    FROM placements p WHERE p.id = sqlc.arg(id) AND p.cluster_id = sqlc.arg(cluster_id) FOR UPDATE
), accepted AS (
    SELECT * FROM previous WHERE accepts_reports AND revision_in_range AND same_attribution
)
UPDATE placements
SET observed_revision = sqlc.arg(observed_revision), ready_replicas = sqlc.arg(ready_replicas),
    -- A late report does not lower the size; a cluster that reports none has none.
    volume_size_gib = CASE WHEN sqlc.narg(volume_size_gib)::integer IS NOT NULL
        THEN GREATEST(placements.volume_size_gib, sqlc.narg(volume_size_gib)) END,
    volume_backup_requested_at = CASE WHEN placements.volume_backup_requested_at
        > COALESCE(sqlc.narg(volume_backup_answered_at)::timestamptz, '-infinity')
        THEN placements.volume_backup_requested_at END,
    volume_disk_since = CASE WHEN sqlc.narg(volume_size_gib)::integer > 0
        THEN COALESCE(placements.volume_disk_since, NOW()) ELSE placements.volume_disk_since END,
    saved_status = sqlc.narg(saved_status), status_updated_at = NOW(), updated_at = NOW()
FROM accepted
WHERE placements.id = accepted.id
RETURNING deployment_id, desired_revision, resource_id, environment_id, region,
          accepted.observed_revision AS previous_revision, accepted.rollout AS previous_rollout,
          (CASE WHEN sqlc.narg(volume_size_gib)::integer > 0 THEN EXISTS (
              SELECT 1 FROM resource_environments re
              WHERE re.resource_id = placements.resource_id AND re.environment_id = placements.environment_id
                AND (re.spec->>'sizeGib')::integer < placements.volume_size_gib
          ) ELSE false END)::boolean AS volume_outgrew_size;

-- name: RequestVolumeBackup :one
-- Gives the volume's placement a new revision, so its cluster receives the request. No deployment changes. The caller
-- holds the volume's lock.
UPDATE placements
SET volume_backup_requested_at = clock_timestamp(),
    desired_revision = desired_revision + 1,
    applied_error = NULL,
    retry_after = NULL,
    apply_attempts = 0,
    apply_failed = false,
    updated_at = NOW()
WHERE resource_id = sqlc.arg(volume_id) AND environment_id = sqlc.arg(environment_id) AND NOT desired_deleted
RETURNING volume_backup_requested_at::timestamptz AS requested_at, cluster_id;

-- name: ForgetSavedStatus :exec
-- Makes the next inventory ask for the placements' status again.
UPDATE placements SET saved_status = NULL
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id);

-- name: NotifyClusterPlacements :exec
SELECT pg_notify('placements', sqlc.arg(cluster_id)::text);

-- name: BeginClusterSync :one
UPDATE clusters
SET sync_generation = sync_generation + 1, updated_at = NOW()
WHERE id = $1 AND removed_at IS NULL
RETURNING sync_generation;

-- name: GetClusterSyncGeneration :one
SELECT sync_generation FROM clusters WHERE id = $1 AND removed_at IS NULL;

-- name: ListResourceEnvironmentPlacements :many
SELECT * FROM placements
WHERE resource_id = $1 AND environment_id = $2 AND NOT desired_deleted AND desired_spec IS NOT NULL
ORDER BY id
FOR UPDATE;

-- name: SuspendOrgPlacements :many
UPDATE placements
SET desired_revision = placements.desired_revision + 1,
    applied_error = NULL,
    retry_after = NULL,
    apply_attempts = 0,
    apply_failed = false,
    ready_replicas = 0,
    updated_at = NOW()
FROM resources r
JOIN workspaces w ON w.id = r.workspace_id
WHERE placements.resource_id = r.id
  AND w.org_id = $1
  AND NOT placements.desired_deleted AND placements.desired_spec IS NOT NULL
RETURNING placements.id, placements.cluster_id, placements.desired_revision;

-- name: ResumeOrgPlacements :many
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
  AND w.org_id = $1
  AND NOT placements.desired_deleted AND placements.desired_spec IS NOT NULL
RETURNING placements.id, placements.cluster_id, placements.desired_revision;
-- name: OpenPlacementWindow :exec
INSERT INTO placement_windows (resource_id, environment_id, cluster_id, workspace_id)
SELECT r.id, sqlc.arg(environment_id), sqlc.arg(cluster_id), r.workspace_id FROM resources r WHERE r.id = sqlc.arg(resource_id)
ON CONFLICT (resource_id, environment_id, cluster_id) WHERE removed_at IS NULL DO NOTHING;

-- name: ClosePlacementWindow :exec
UPDATE placement_windows pw
SET removed_at = NOW()
WHERE pw.resource_id = $1 AND pw.cluster_id = $2 AND pw.removed_at IS NULL
  AND NOT EXISTS (
    SELECT 1 FROM placements p
    WHERE p.resource_id = $1 AND p.cluster_id = $2
      AND p.environment_id = pw.environment_id AND NOT p.desired_deleted
  );

-- name: ListClusterPlacementWindows :many
-- Returns each workspace's windows on the cluster that are open or closed after since,
-- merged into non-overlapping intervals.
WITH starts AS (
    SELECT id, workspace_id, placed_at, COALESCE(removed_at, 'infinity') AS ends_at,
        CASE WHEN placed_at <= MAX(COALESCE(removed_at, 'infinity')) OVER (
            PARTITION BY workspace_id ORDER BY placed_at, id
            ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING
        ) THEN 0 ELSE 1 END AS starts_interval
    FROM placement_windows
    WHERE cluster_id = sqlc.arg(cluster_id)::uuid
      AND (removed_at IS NULL OR removed_at > sqlc.arg(since)::timestamptz)
), intervals AS (
    SELECT id, workspace_id, placed_at, ends_at,
        SUM(starts_interval) OVER (PARTITION BY workspace_id ORDER BY placed_at, id) AS interval_number
    FROM starts
), merged AS (
    SELECT MIN(placed_at) AS placed_at, (ARRAY_AGG(id ORDER BY ends_at DESC))[1] AS last_id
    FROM intervals
    GROUP BY workspace_id, interval_number
)
SELECT pw.workspace_id, m.placed_at::timestamptz AS placed_at, pw.removed_at
FROM merged m
JOIN placement_windows pw ON pw.id = m.last_id
ORDER BY m.placed_at, pw.workspace_id;

-- name: ListUnplacedEnvironments :many
-- Lists the given environments that are deleted, or have no placement open or removed after since on the cluster.
SELECT given.id::uuid AS id FROM unnest(sqlc.arg(ids)::uuid[]) AS given(id)
WHERE NOT EXISTS (
    SELECT 1 FROM placement_windows pw
    JOIN environments e ON e.id = pw.environment_id
    WHERE pw.environment_id = given.id AND pw.cluster_id = sqlc.arg(cluster_id)
      AND (pw.removed_at IS NULL OR pw.removed_at > sqlc.arg(since)::timestamptz)
);

-- name: ListClusterPlacementResources :many
-- Lists the resources of the workspaces with a placement on the cluster that is open or was removed after since.
SELECT r.id::text AS id, r.workspace_id::text AS workspace_id FROM resources r
WHERE r.workspace_id IN (
    SELECT workspace_id FROM placement_windows
    WHERE cluster_id = sqlc.arg(cluster_id)
      AND (removed_at IS NULL OR removed_at > sqlc.arg(since)::timestamptz)
);

-- name: DeleteExpiredPlacementWindows :execrows
DELETE FROM placement_windows
WHERE removed_at <= sqlc.arg(cutoff)::timestamptz;

-- name: ChangePlacementProblemReason :execrows
-- Changes nothing while the placement's volume is being deleted. A placement whose applies gave up keeps the earlier
-- start.
UPDATE placements p SET problem_reason = sqlc.arg(reason),
    problem_since = CASE WHEN sqlc.arg(reason) <> ''
        THEN LEAST(sqlc.arg(since)::timestamptz, CASE WHEN p.apply_failed THEN p.problem_since END)
        ELSE p.problem_since END
WHERE p.id = sqlc.arg(id) AND p.problem_reason <> sqlc.arg(reason) AND NOT EXISTS (
    SELECT 1 FROM resource_environments re
    WHERE re.resource_id = p.resource_id AND re.environment_id = p.environment_id AND re.volume_delete_after IS NOT NULL
);

-- name: LockClusterSyncGeneration :one
SELECT sync_generation FROM clusters
WHERE id = $1 AND removed_at IS NULL
FOR SHARE;

-- name: RestartResourcePlacements :many
WITH restarted AS (
    UPDATE placements
    SET desired_revision = desired_revision + 1,
        restarted_at = NOW(),
        status = 'deploying', deployed = false, completed_at = NULL,
        desired_spec = jsonb_set(desired_spec, '{app_spec,restartedAt}',
            to_jsonb(sqlc.arg(restart_time)::text)),
        applied_error = NULL,
        retry_after = NULL,
        apply_attempts = 0,
        apply_failed = false,
        updated_at = NOW()
    WHERE placements.resource_id = sqlc.arg(resource_id)
      AND placements.environment_id = sqlc.arg(environment_id)
      AND (sqlc.arg(region)::text = '' OR placements.region = sqlc.arg(region))
      AND NOT desired_deleted AND desired_spec IS NOT NULL
    RETURNING cluster_id, deployment_id
)
SELECT cluster_id, deployment_id FROM restarted;

-- name: RetireOtherRegionPlacements :many
UPDATE placements SET desired_deleted = true, desired_spec = NULL, pending_deployment_id = NULL,
 desired_revision = desired_revision + CASE WHEN desired_deleted THEN 0 ELSE 1 END, applied_error = NULL, retry_after = NULL,
 apply_attempts = 0, apply_failed = false, updated_at = NOW()
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id)
 AND region = sqlc.arg(region) AND cluster_id <> sqlc.arg(cluster_id) AND (NOT desired_deleted OR pending_deployment_id IS NOT NULL)
RETURNING id, cluster_id, desired_revision;

-- name: GetPlacementTraceparent :one
SELECT d.traceparent
FROM placements p
JOIN deployments d ON d.id = p.deployment_id
WHERE p.id = $1;

-- name: GetDatabaseTime :one
SELECT NOW()::timestamptz AS database_time;

-- name: ListOtherRegionPlacements :many
SELECT cluster_id FROM placements
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id)
  AND region = sqlc.arg(region) AND cluster_id <> sqlc.arg(cluster_id)
  AND (NOT desired_deleted OR pending_deployment_id IS NOT NULL);

-- name: RewritePlacementSpec :one
UPDATE placements SET desired_spec = sqlc.arg(desired_spec), desired_revision = desired_revision + 1,
    applied_error = NULL, retry_after = NULL, apply_attempts = 0, apply_failed = false, updated_at = NOW()
WHERE id = sqlc.arg(id) AND cluster_id = sqlc.arg(cluster_id)
RETURNING desired_revision;
