-- Deployment queries

-- name: CreateDeployment :one
INSERT INTO deployment_requests (resource_id, spec, spec_version, environment_id, plain_env, secret_env, requested_by_audit_id, commit_sha, commit_dirty, trigger, source_deployment_id, traceparent, build_id, image_repository, image_digest, image_tag, idempotency_key, request_hash)
VALUES (sqlc.arg(resource_id), sqlc.arg(spec), sqlc.arg(spec_version), sqlc.arg(environment_id), sqlc.arg(plain_env), sqlc.arg(secret_env), sqlc.arg(requested_by_audit_id), sqlc.narg(commit_sha), sqlc.arg(commit_dirty), sqlc.arg(trigger), sqlc.narg(source_deployment_id), sqlc.narg(traceparent), sqlc.narg(build_id), sqlc.arg(image_repository), sqlc.arg(image_digest), sqlc.arg(image_tag), sqlc.narg(idempotency_key), sqlc.narg(request_hash)) RETURNING id;

-- name: LockDeploymentIdempotencyKey :exec
SELECT pg_advisory_xact_lock(sqlc.arg(class)::int, hashtext(sqlc.arg(key)::text));

-- name: GetDeploymentByIdempotencyKey :one
SELECT * FROM deployments
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id)
  AND idempotency_key = sqlc.arg(idempotency_key)::text;

-- name: ReserveBuildPlacement :exec
WITH request AS MATERIALIZED (
    SELECT d.id, d.resource_id, d.environment_id FROM deployment_requests d WHERE d.id = sqlc.arg(deployment_id)
), finished AS (
    INSERT INTO deployment_region_results (deployment_id, cluster_id, region, outcome, deployed, completed_at, revision, snapshot, superseded_by)
    SELECT p.pending_deployment_id, p.cluster_id, p.region, 'canceled', false, NOW(), 0, '{}', d.id
    FROM placements p JOIN request d USING (resource_id, environment_id)
    WHERE p.region = sqlc.arg(region) AND p.pending_deployment_id IS NOT NULL AND p.pending_deployment_id <> d.id
    ON CONFLICT (deployment_id, region) DO UPDATE SET outcome = EXCLUDED.outcome, completed_at = EXCLUDED.completed_at,
        snapshot = EXCLUDED.snapshot, cluster_id = EXCLUDED.cluster_id, superseded_by = EXCLUDED.superseded_by
), unused AS (
    DELETE FROM placements p USING request d
    WHERE p.resource_id = d.resource_id AND p.environment_id = d.environment_id AND p.region = sqlc.arg(region)
      AND p.cluster_id <> sqlc.arg(cluster_id) AND p.pending_deployment_id IS NOT NULL
      AND p.desired_spec IS NULL AND NOT p.desired_deleted
), cleared AS (
    UPDATE placements p SET pending_deployment_id = NULL FROM request d
    WHERE p.resource_id = d.resource_id AND p.environment_id = d.environment_id AND p.region = sqlc.arg(region)
      AND p.cluster_id <> sqlc.arg(cluster_id) AND p.pending_deployment_id IS NOT NULL
      AND (p.desired_spec IS NOT NULL OR p.desired_deleted)
)
INSERT INTO placements (resource_id, environment_id, cluster_id, region, pending_deployment_id, desired_revision)
SELECT d.resource_id, d.environment_id, sqlc.arg(cluster_id), sqlc.arg(region), d.id, 0 FROM request d
ON CONFLICT (resource_id, environment_id, cluster_id) DO UPDATE
SET pending_deployment_id = EXCLUDED.pending_deployment_id, updated_at = NOW();

-- name: AdmitPlacement :exec
UPDATE placements p
SET capacity_holds = COALESCE((
        SELECT jsonb_agg(h.value) FROM jsonb_array_elements(p.capacity_holds) AS h(value)
        JOIN deployment_regions r ON r.deployment_id = (h.value->>'deploymentId')::uuid AND r.region = p.region
        WHERE r.status NOT IN ('canceled','superseded')
          AND ((h.value->>'placedAt')::timestamptz IS NULL OR (h.value->>'placedAt')::timestamptz > (
              SELECT capacity_reported_at FROM cluster_heartbeats WHERE cluster_id = p.cluster_id))
    ), '[]'::jsonb) || jsonb_build_array(jsonb_build_object(
        'deploymentId', sqlc.arg(deployment_id)::uuid,
        'replicas', sqlc.arg(admitted_replicas)::int,
        'cpu', sqlc.arg(admitted_cpu_millicores)::bigint,
        'memory', sqlc.arg(admitted_memory_bytes)::bigint,
        'node', sqlc.arg(admitted_node)::text,
        'placedAt', CASE WHEN p.pending_deployment_id = sqlc.arg(deployment_id) THEN NULL ELSE p.placed_at END))
WHERE p.cluster_id = sqlc.arg(cluster_id) AND (p.deployment_id = sqlc.arg(deployment_id) OR p.pending_deployment_id = sqlc.arg(deployment_id));

-- name: FinishPlacementRegions :exec
WITH finishing AS (
    SELECT p.*, p.started_at IS NULL AND p.status IN ('pending','deploying','running','degraded') AS unstarted
    FROM placements p WHERE p.resource_id = sqlc.arg(resource_id) AND p.environment_id = sqlc.arg(environment_id)
      AND p.cluster_id = sqlc.arg(cluster_id) AND p.deployment_id IS NOT NULL
), current AS (
    INSERT INTO deployment_region_results (deployment_id, cluster_id, region, outcome, deployed, placed_at, started_at, completed_at, revision, snapshot, superseded_by)
    SELECT p.deployment_id, p.cluster_id, p.region,
           CASE WHEN p.unstarted THEN 'canceled'::placement_status ELSE p.status END,
           p.deployed, p.placed_at, p.started_at,
           CASE WHEN p.started_at IS NULL THEN COALESCE(p.completed_at,NOW()) ELSE p.completed_at END,
           p.desired_revision,
           CASE WHEN p.reported_deployment_id = p.deployment_id THEN p.rollout ELSE '{}'::jsonb END,
           CASE WHEN p.unstarted THEN sqlc.narg(next_deployment_id)::uuid ELSE NULL END
    FROM finishing p
    ON CONFLICT (deployment_id,region) DO UPDATE SET outcome = EXCLUDED.outcome, deployed = EXCLUDED.deployed,
       placed_at = EXCLUDED.placed_at, started_at = EXCLUDED.started_at, completed_at = EXCLUDED.completed_at,
       revision = CASE WHEN EXCLUDED.snapshot = '{}'::jsonb THEN deployment_region_results.revision ELSE EXCLUDED.revision END,
       snapshot = CASE WHEN EXCLUDED.snapshot = '{}'::jsonb THEN deployment_region_results.snapshot ELSE EXCLUDED.snapshot END,
       cluster_id = EXCLUDED.cluster_id, superseded_by = EXCLUDED.superseded_by
)
    INSERT INTO deployment_region_results (deployment_id, cluster_id, region, outcome, deployed, completed_at, revision, snapshot, superseded_by)
    SELECT p.pending_deployment_id, p.cluster_id, p.region, 'canceled', false, NOW(), 0, '{}', sqlc.narg(next_deployment_id)::uuid
    FROM placements p WHERE p.resource_id = sqlc.arg(resource_id) AND p.environment_id = sqlc.arg(environment_id)
      AND p.cluster_id = sqlc.arg(cluster_id) AND p.pending_deployment_id IS NOT NULL
      AND p.pending_deployment_id IS DISTINCT FROM sqlc.narg(next_deployment_id)::uuid
    ON CONFLICT (deployment_id,region) DO UPDATE SET outcome = EXCLUDED.outcome, completed_at = EXCLUDED.completed_at,
       snapshot = EXCLUDED.snapshot, cluster_id = EXCLUDED.cluster_id, superseded_by = EXCLUDED.superseded_by
;

-- name: FinishPendingRegion :exec
WITH finished AS (
    INSERT INTO deployment_region_results (deployment_id, cluster_id, region, outcome, deployed, completed_at, revision, snapshot)
    SELECT p.pending_deployment_id, p.cluster_id, p.region, sqlc.arg(outcome)::placement_status, false, NOW(), 0, sqlc.arg(snapshot)::jsonb
    FROM placements p WHERE p.pending_deployment_id = sqlc.arg(deployment_id) AND p.cluster_id = sqlc.arg(cluster_id)
    ON CONFLICT (deployment_id,region) DO UPDATE SET outcome = EXCLUDED.outcome, completed_at = EXCLUDED.completed_at, snapshot = EXCLUDED.snapshot
)
, unused AS (
    DELETE FROM placements p WHERE p.pending_deployment_id = sqlc.arg(deployment_id)
      AND p.cluster_id = sqlc.arg(cluster_id) AND p.desired_spec IS NULL AND NOT p.desired_deleted
)
UPDATE placements p SET pending_deployment_id = NULL WHERE p.pending_deployment_id = sqlc.arg(deployment_id)
  AND p.cluster_id = sqlc.arg(cluster_id) AND (p.desired_spec IS NOT NULL OR p.desired_deleted);

-- name: ListRunningPlacements :many
-- The placement each of the resources runs in the environment on each cluster: the newest one handed to the
-- cluster that has been deployed and is still live, with its reported ready and desired replica counts. A
-- placement that was never deployed does not count as running: a deploy cancels it.
SELECT DISTINCT ON (d.resource_id, dp.cluster_id) d.resource_id, dp.cluster_id, dp.desired_replicas,
       COALESCE(p.ready_replicas, 0)::int AS ready_replicas,
       COALESCE((observed.snapshot->>'desiredReplicas')::int, 0)::int AS observed_desired_replicas
FROM deployment_requests d
JOIN deployment_regions dp ON dp.deployment_id = d.id
LEFT JOIN placements p ON p.resource_id = d.resource_id AND p.environment_id = d.environment_id
    AND p.cluster_id = dp.cluster_id AND NOT p.desired_deleted
LEFT JOIN placement_observations observed ON observed.placement_id = p.id
WHERE d.environment_id = sqlc.arg(environment_id) AND d.resource_id = ANY(sqlc.arg(resource_ids)::uuid[])
  AND dp.placed_at IS NOT NULL AND dp.started_at IS NOT NULL
  AND dp.status NOT IN ('canceled', 'superseded', 'failed')
ORDER BY d.resource_id, dp.cluster_id, dp.placed_at DESC;


-- name: GetDeploymentByID :one
SELECT * FROM deployments WHERE id = $1;

-- name: ListDeploymentPlacements :many
SELECT * FROM deployment_regions WHERE deployment_id = $1 ORDER BY region, cluster_id;

-- name: ListDeploymentRegionViews :many
-- The regions of the deployments, each with the newest earlier deployment of its resource's environment
-- in that region (the nil UUID for none), whether the region runs or is building it, and while it does,
-- the replicas each placement of the region last reported, ordered by placement.
SELECT dp.deployment_id, dp.cluster_id, dp.region, COALESCE(dp.desired_replicas, 0)::int AS desired_replicas,
       dp.status, dp.image, dp.started_at, dp.completed_at, dp.superseded_by, dp.revision, dp.snapshot,
       -- A scalar subquery looks the previous deployment up per row; a join plans as a hash of every deployment.
       (SELECT older.id FROM deployment_requests older
        JOIN deployment_regions odp ON odp.deployment_id = older.id
        WHERE older.resource_id = d.resource_id AND older.environment_id = d.environment_id
          AND odp.region = dp.region AND (older.created_at, older.id) < (d.created_at, d.id)
        ORDER BY older.created_at DESC, older.id DESC LIMIT 1) AS previous_deployment_id,
       l.live,
       -- l.live skips reading the observations of a region that is not live.
       ARRAY(SELECT o.replicas FROM placement_observations o
             WHERE l.live AND o.resource_id = d.resource_id AND o.environment_id = d.environment_id
               AND o.region = dp.region
             ORDER BY o.placement_id)::jsonb[] AS observed
FROM deployment_regions dp
-- deployment_requests holds the resource, environment and creation time without the deployments view's status.
JOIN deployment_requests d ON d.id = dp.deployment_id
-- OFFSET 0 keeps the live check a lookup per region rather than a hash of every live region.
CROSS JOIN LATERAL (SELECT EXISTS (
    SELECT 1 FROM live_regions l
    WHERE l.resource_id = d.resource_id AND l.environment_id = d.environment_id
      AND l.cluster_id = dp.cluster_id AND l.deployment_id = dp.deployment_id OFFSET 0) AS live) l
WHERE dp.deployment_id = ANY(sqlc.arg(deployment_ids)::uuid[])
ORDER BY dp.deployment_id, dp.region, dp.cluster_id;

-- name: ListResourceDeployments :many
SELECT sqlc.embed(d), r.type AS resource_type, r.name AS resource_name,
       rb.principal AS requested_by,
       cb.principal AS canceled_by,
       COALESCE(b.git_commit_message, '')::text AS commit_message
FROM deployments d
JOIN resources r ON r.id = d.resource_id
JOIN workspaces w ON w.id = r.workspace_id
JOIN audit_principals rb ON rb.id = d.requested_by_audit_id
LEFT JOIN audit_principals cb ON cb.id = d.canceled_by_audit_id
LEFT JOIN builds b ON b.id = d.build_id
WHERE d.resource_id = sqlc.arg('resource_id')
  AND (sqlc.narg('environment_id')::uuid IS NULL OR d.environment_id = sqlc.narg('environment_id'))
  AND (sqlc.arg('system_read')::bool
       OR w.org_id = ANY(sqlc.arg('organization_ids')::uuid[])
       OR w.id = ANY(sqlc.arg('workspace_ids')::uuid[])
       OR r.id = ANY(sqlc.arg('resource_ids')::uuid[]))
  AND (sqlc.narg('since')::timestamptz IS NULL OR d.created_at >= sqlc.narg('since'))
  AND (sqlc.narg('until')::timestamptz IS NULL OR d.created_at < sqlc.narg('until'))
  AND (COALESCE(cardinality(sqlc.arg('statuses')::text[]), 0) = 0 OR d.status::text = ANY(sqlc.arg('statuses')::text[]))
  AND (sqlc.narg('build_id')::uuid IS NULL OR d.build_id = sqlc.narg('build_id'))
  AND (sqlc.narg('page_token')::text IS NULL
       OR (d.created_at, d.id) < (
         sqlc.narg('page_created_at')::timestamptz,
         sqlc.narg('page_token')::uuid
       ))
ORDER BY d.created_at DESC, d.id DESC
LIMIT sqlc.arg('page_size');

-- name: ListEnvironmentDeployments :many
-- Picks the page before it computes each deployment's status, which reads the deployment's regions.
SELECT sqlc.embed(d), r.type AS resource_type, r.name AS resource_name,
       rb.principal AS requested_by,
       cb.principal AS canceled_by,
       COALESCE(b.git_commit_message, '')::text AS commit_message
FROM (
  SELECT p.id FROM deployments p
  JOIN resources pr ON pr.id = p.resource_id
  JOIN workspaces w ON w.id = pr.workspace_id
  WHERE pr.workspace_id = sqlc.arg('workspace_id')
    AND p.environment_id = sqlc.arg('environment_id')
    AND (sqlc.arg('system_read')::bool
         OR w.org_id = ANY(sqlc.arg('organization_ids')::uuid[])
         OR w.id = ANY(sqlc.arg('workspace_ids')::uuid[])
         OR pr.id = ANY(sqlc.arg('resource_ids')::uuid[]))
    AND (sqlc.narg('since')::timestamptz IS NULL OR p.created_at >= sqlc.narg('since'))
    AND (sqlc.narg('until')::timestamptz IS NULL OR p.created_at < sqlc.narg('until'))
    AND (COALESCE(cardinality(sqlc.arg('statuses')::text[]), 0) = 0 OR p.status::text = ANY(sqlc.arg('statuses')::text[]))
    AND (sqlc.narg('build_id')::uuid IS NULL OR p.build_id = sqlc.narg('build_id'))
    AND (sqlc.narg('page_token')::text IS NULL
         OR (p.created_at, p.id) < (
           sqlc.narg('page_created_at')::timestamptz,
           sqlc.narg('page_token')::uuid
         ))
  ORDER BY p.created_at DESC, p.id DESC
  LIMIT sqlc.arg('page_size')
) page
JOIN deployments d ON d.id = page.id
JOIN resources r ON r.id = d.resource_id
JOIN audit_principals rb ON rb.id = d.requested_by_audit_id
LEFT JOIN audit_principals cb ON cb.id = d.canceled_by_audit_id
LEFT JOIN builds b ON b.id = d.build_id
ORDER BY d.created_at DESC, d.id DESC;

-- name: CountDeployments :one
SELECT COUNT(*) FROM (
  SELECT 1 FROM deployments d
  JOIN resources r ON r.id = d.resource_id
  JOIN workspaces w ON w.id = r.workspace_id
  WHERE (sqlc.narg('resource_id')::uuid IS NULL OR d.resource_id = sqlc.narg('resource_id'))
    AND (sqlc.narg('workspace_id')::uuid IS NULL OR r.workspace_id = sqlc.narg('workspace_id'))
    AND (sqlc.narg('environment_id')::uuid IS NULL OR d.environment_id = sqlc.narg('environment_id'))
    AND (sqlc.arg('system_read')::bool
         OR w.org_id = ANY(sqlc.arg('organization_ids')::uuid[])
         OR w.id = ANY(sqlc.arg('workspace_ids')::uuid[])
         OR r.id = ANY(sqlc.arg('resource_ids')::uuid[]))
    AND (sqlc.narg('since')::timestamptz IS NULL OR d.created_at >= sqlc.narg('since'))
    AND (sqlc.narg('until')::timestamptz IS NULL OR d.created_at < sqlc.narg('until'))
    AND (COALESCE(cardinality(sqlc.arg('statuses')::text[]), 0) = 0 OR d.status::text = ANY(sqlc.arg('statuses')::text[]))
    AND (sqlc.narg('build_id')::uuid IS NULL OR d.build_id = sqlc.narg('build_id'))
  LIMIT sqlc.arg('row_limit')
) capped;

-- name: QueryDeploymentBuckets :many
-- Splits [since, until) into bucket_count equal buckets by creation time, in exact numeric arithmetic.
WITH matched AS (
  SELECT d.id, d.status, d.created_at, d.resource_id, r.name AS resource_name,
         concat_ws('@', concat_ws(':', d.image_repository, NULLIF(d.image_tag, '')),
                   NULLIF(d.image_digest, '')) AS image,
         CASE WHEN sqlc.arg('group_by_resource')::bool THEN d.resource_id ELSE '00000000-0000-0000-0000-000000000000'::uuid END AS group_id,
         div(EXTRACT(EPOCH FROM d.created_at - sqlc.arg('since')::timestamptz) * sqlc.arg('bucket_count')::int,
             EXTRACT(EPOCH FROM sqlc.arg('until')::timestamptz - sqlc.arg('since')::timestamptz)) AS bucket
  FROM deployments d
  JOIN resources r ON r.id = d.resource_id
  JOIN workspaces w ON w.id = r.workspace_id
  WHERE r.workspace_id = sqlc.arg('workspace_id')
    AND d.environment_id = sqlc.arg('environment_id')
    AND (COALESCE(cardinality(sqlc.arg('filter_resource_ids')::uuid[]), 0) = 0 OR d.resource_id = ANY(sqlc.arg('filter_resource_ids')::uuid[]))
    AND (sqlc.arg('system_read')::bool
         OR w.org_id = ANY(sqlc.arg('organization_ids')::uuid[])
         OR w.id = ANY(sqlc.arg('workspace_ids')::uuid[])
         OR r.id = ANY(sqlc.arg('resource_ids')::uuid[]))
    AND d.created_at >= sqlc.arg('since')
    AND d.created_at < sqlc.arg('until')
),
statuses AS (
  SELECT group_id, bucket, jsonb_object_agg(status, n) AS counts
  FROM (SELECT group_id, bucket, status, COUNT(*) AS n FROM matched GROUP BY group_id, bucket, status) s
  GROUP BY group_id, bucket
),
totals AS (
  SELECT group_id, bucket, COUNT(*) AS deployment_count,
         to_timestamp(AVG(EXTRACT(EPOCH FROM created_at))::float8) AS mean_created_at,
         (array_agg(id ORDER BY created_at DESC, id DESC))[1:sqlc.arg('max_deployments')::int] AS recent_ids
  FROM matched
  GROUP BY group_id, bucket
),
listed AS MATERIALIZED (
  SELECT t.group_id, t.bucket, i.id, i.ord
  FROM totals t CROSS JOIN LATERAL unnest(t.recent_ids) WITH ORDINALITY i(id, ord)
),
recent AS (
  SELECT l.group_id, l.bucket,
         jsonb_agg(jsonb_build_object('id', md.id, 'resource_id', md.resource_id, 'resource_name', md.resource_name,
                                      'status', md.status, 'created_at', md.created_at,
                                      'image', COALESCE(md.image, '')) ORDER BY l.ord) AS deployments
  FROM listed l JOIN matched md ON md.id = l.id
  GROUP BY l.group_id, l.bucket
)
SELECT t.group_id, t.bucket::int AS bucket, t.deployment_count::int AS deployment_count,
       t.mean_created_at::timestamptz AS mean_created_at, s.counts::jsonb AS status_counts,
       COALESCE(r.deployments, '[]'::jsonb)::jsonb AS deployments
FROM totals t
JOIN statuses s ON s.group_id = t.group_id AND s.bucket = t.bucket
LEFT JOIN recent r ON r.group_id = t.group_id AND r.bucket = t.bucket
ORDER BY t.group_id, t.bucket;

-- name: GetDeploymentView :one
SELECT sqlc.embed(d), r.type AS resource_type, r.name AS resource_name,
       rb.principal AS requested_by,
       cb.principal AS canceled_by,
       COALESCE(b.git_commit_message, '')::text AS commit_message
FROM deployments d
JOIN resources r ON r.id = d.resource_id
JOIN audit_principals rb ON rb.id = d.requested_by_audit_id
LEFT JOIN audit_principals cb ON cb.id = d.canceled_by_audit_id
LEFT JOIN builds b ON b.id = d.build_id
WHERE d.id = $1;

-- name: GetDeploymentResourceID :one
SELECT resource_id FROM deployments WHERE id = $1;

-- name: ListLiveDeploymentsForResource :many
SELECT sqlc.embed(d), l.cluster_id, l.region, l.desired_replicas, l.status AS placement_status
FROM live_regions l
JOIN deployments d ON d.id = l.deployment_id
WHERE l.resource_id = $1
ORDER BY l.environment_id, d.created_at DESC, d.id DESC, l.region, l.cluster_id;

-- name: ListLiveDeploymentsForEnvironment :many
SELECT sqlc.embed(d), l.cluster_id, l.region, l.desired_replicas, l.status AS placement_status
FROM live_regions l
JOIN deployments d ON d.id = l.deployment_id
WHERE l.environment_id = $1
ORDER BY l.resource_id, d.created_at DESC, d.id DESC, l.region, l.cluster_id;

-- name: GetLiveDeploymentForRegion :one
SELECT sqlc.embed(d), l.cluster_id, l.region, l.desired_replicas, l.status AS placement_status
FROM live_regions l
JOIN deployments d ON d.id = l.deployment_id
WHERE l.resource_id = $1 AND l.environment_id = $2 AND l.region = $3
ORDER BY d.created_at DESC, d.id DESC
LIMIT 1;

-- name: ListResourcesRunningOutsideEnvironment :many
SELECT DISTINCT resource_id FROM live_regions
WHERE resource_id = ANY(sqlc.arg(resource_ids)::uuid[])
  AND environment_id <> sqlc.arg(environment_id);

-- name: SetPlacementPhase :execrows
UPDATE placements SET status = sqlc.arg(status),
    completed_at = CASE WHEN rollout_ended(sqlc.arg(status)::placement_status::text)
        THEN COALESCE(completed_at,NOW()) ELSE NULL END,
    updated_at = NOW()
WHERE deployment_id = sqlc.arg(deployment_id)::uuid AND cluster_id = sqlc.arg(cluster_id)
  AND status::text = ANY(sqlc.arg(from_statuses)::text[]);

-- name: MarkPlacementDeployed :execrows
UPDATE placements SET deployed = true, started_at = COALESCE(started_at,NOW()), updated_at = NOW()
WHERE deployment_id = sqlc.arg(deployment_id)::uuid AND cluster_id = sqlc.arg(cluster_id) AND status = 'running' AND NOT deployed;

-- name: RecordDeploymentTimes :one
WITH state AS MATERIALIZED (
    SELECT current.id, current.status, current.ready FROM deployments current WHERE current.id = sqlc.arg(id)
), recorded AS (
    UPDATE deployment_requests d
    SET started_at = CASE WHEN state.ready THEN COALESCE(d.started_at,NOW()) ELSE d.started_at END,
        completed_at = CASE WHEN rollout_ended(state.status::text)
            THEN COALESCE(d.completed_at,NOW()) ELSE NULL END,
        updated_at = CASE WHEN state.status <> sqlc.arg(previous_status)::deployment_status THEN NOW() ELSE d.updated_at END
    FROM state WHERE d.id = state.id
    RETURNING d.id
)
SELECT state.status, state.ready FROM state JOIN recorded ON recorded.id = state.id;

-- name: GetDeploymentEvent :one
SELECT d.resource_id, d.environment_id, d.build_id, r.name AS resource_name, r.type AS resource_type,
       (re.volume_delete_after IS NOT NULL)::boolean AS volume_deleting
FROM deployments d
JOIN resources r ON r.id = d.resource_id
LEFT JOIN resource_environments re ON re.resource_id = d.resource_id AND re.environment_id = d.environment_id
WHERE d.id = $1;

-- name: PruneDeploymentHistory :execrows
-- Deletes the resource's deployments in the environment past the newest keep, except unfinished
-- ones, those a region still runs or reports, those used by an unfinished or held Job for a job run,
-- and those whose idempotency key a client may still retry within a day.
DELETE FROM deployment_requests d
WHERE d.id IN (
    SELECT old.id FROM deployments old
    WHERE old.resource_id = sqlc.arg(resource_id) AND old.environment_id = sqlc.arg(environment_id)
    ORDER BY old.created_at DESC, old.id DESC
    OFFSET sqlc.arg(keep)::int
)
  AND rollout_ended((SELECT status FROM deployments WHERE id = d.id)::text)
  AND (d.idempotency_key IS NULL OR d.created_at < NOW() - INTERVAL '1 day')
  AND NOT EXISTS (SELECT 1 FROM referenced_deployments used WHERE used.id = d.id);

-- name: LockPlacementResource :one
SELECT r.id, p.desired_revision FROM resources r JOIN placements p ON p.resource_id = r.id
WHERE p.id = $1 AND p.cluster_id = $2 FOR UPDATE OF r;

-- name: ListBuildingDeployments :many
SELECT * FROM deployments
WHERE build_id = sqlc.arg(build_id)::uuid
 AND status = 'building'
ORDER BY id;

-- name: SetDeploymentBuildImage :exec
WITH holds AS (
    UPDATE placements p SET capacity_holds = (
        SELECT COALESCE(jsonb_agg(CASE WHEN (h.value->>'deploymentId')::uuid = sqlc.arg(id)
            THEN jsonb_set(h.value,'{placedAt}',to_jsonb(p.placed_at)) ELSE h.value END),'[]')
        FROM jsonb_array_elements(p.capacity_holds) AS h(value))
    WHERE p.deployment_id = sqlc.arg(id)
)
UPDATE deployment_requests d SET image_digest = sqlc.arg(image_digest), image_tag = ''
WHERE d.id = sqlc.arg(id) AND d.image_digest = '';

-- name: GetDeploymentPlacement :one
SELECT * FROM deployment_regions WHERE deployment_id = $1 AND cluster_id = $2;

-- name: LockDeployment :exec
SELECT id FROM deployment_requests WHERE id = $1 FOR UPDATE;

-- name: PreviousRunningDeploymentForCluster :one
-- The newest deployment older than the given one whose placement on the cluster ran and still
-- serves, including one a restart rolls again.
SELECT previous.* FROM deployment_regions dp
JOIN deployments previous ON previous.id = dp.deployment_id
JOIN deployments current ON current.id = sqlc.arg(deployment_id)
WHERE dp.cluster_id = sqlc.arg(cluster_id)
  AND previous.resource_id = current.resource_id
  AND previous.environment_id = current.environment_id
  AND (previous.created_at, previous.id) < (current.created_at, current.id)
  AND dp.started_at IS NOT NULL
  AND dp.status IN ('deploying', 'running', 'degraded')
ORDER BY previous.created_at DESC, previous.id DESC
LIMIT 1;

-- name: PreviousLiveDeploymentForCluster :one
-- The newest deployment older than the given one whose placement on the cluster served and did
-- not fail.
SELECT previous.* FROM deployment_regions dp
JOIN deployments previous ON previous.id = dp.deployment_id
JOIN deployments current ON current.id = sqlc.arg(deployment_id)
WHERE dp.cluster_id = sqlc.arg(cluster_id)
  AND previous.resource_id = current.resource_id
  AND previous.environment_id = current.environment_id
  AND (previous.created_at, previous.id) < (current.created_at, current.id)
  AND dp.started_at IS NOT NULL
  AND dp.status IN ('running', 'degraded', 'superseded')
ORDER BY previous.created_at DESC, previous.id DESC
LIMIT 1;

-- name: SetDeploymentCanceledBy :exec
UPDATE deployment_requests SET canceled_by_audit_id = sqlc.arg(canceled_by_audit_id)::uuid
WHERE id = sqlc.arg(id);

-- name: BuildUsedByOtherDeployments :one
SELECT EXISTS (
    SELECT 1 FROM deployments
    WHERE build_id = sqlc.arg(build_id)::uuid
      AND status IN ('building', 'deploying')
      AND id <> sqlc.arg(deployment_id)
);

-- name: RecordRegionFinish :exec
INSERT INTO deployment_region_results(deployment_id,cluster_id,region,outcome,deployed,placed_at,started_at,completed_at,revision,snapshot)
SELECT p.deployment_id,p.cluster_id,p.region,p.status,p.deployed,p.placed_at,p.started_at,p.completed_at,p.desired_revision,
       CASE WHEN p.reported_deployment_id=p.deployment_id THEN p.rollout ELSE '{}'::jsonb END
FROM placements p WHERE p.deployment_id=sqlc.arg(deployment_id)::uuid AND p.cluster_id=sqlc.arg(cluster_id)::uuid
  AND NOT p.desired_deleted
ON CONFLICT(deployment_id,region) DO UPDATE SET outcome=EXCLUDED.outcome,deployed=EXCLUDED.deployed,
    placed_at=EXCLUDED.placed_at,started_at=EXCLUDED.started_at,completed_at=EXCLUDED.completed_at,
    revision=EXCLUDED.revision,snapshot=EXCLUDED.snapshot,superseded_by=NULL
WHERE deployment_region_results.revision <> EXCLUDED.revision
   OR deployment_region_results.outcome <> EXCLUDED.outcome;

-- name: ListPlacedDeploymentsForRestart :many
SELECT d.* FROM deployments d
WHERE EXISTS (
    SELECT 1 FROM placements p WHERE p.deployment_id = d.id
      AND p.resource_id = sqlc.arg(resource_id) AND p.environment_id = sqlc.arg(environment_id)
      AND (sqlc.arg(region)::text = '' OR p.region = sqlc.arg(region))
      AND NOT p.desired_deleted AND p.desired_spec IS NOT NULL
);

-- name: FinishReplacedRegions :many
-- The returned deployment projections precede this statement's writes. The next statement sees
-- the saved regional finishes, so aggregate transition events compare the two under the resource lock.
WITH finished AS (
    UPDATE deployment_region_results r
    SET outcome = 'superseded', completed_at = p.started_at, superseded_by = p.deployment_id
    FROM placements p, deployment_requests current, deployment_requests previous
    WHERE p.deployment_id = sqlc.arg(deployment_id)::uuid AND p.deployed AND NOT p.desired_deleted
      AND current.id = p.deployment_id AND previous.id = r.deployment_id
      AND previous.resource_id = current.resource_id AND previous.environment_id = current.environment_id
      AND (previous.created_at,previous.id) < (current.created_at,current.id)
      AND r.region = p.region AND r.started_at IS NOT NULL
      AND r.outcome IN ('deploying','running','degraded')
      AND NOT EXISTS (SELECT 1 FROM placements active WHERE active.deployment_id = r.deployment_id
                      AND active.region = r.region AND NOT active.desired_deleted)
    RETURNING r.deployment_id
)
SELECT d.* FROM deployments d WHERE d.id IN (SELECT deployment_id FROM finished);

-- name: ListDisplacedDeployments :many
SELECT d.* FROM deployments d
WHERE d.id IN (
    SELECT p.deployment_id FROM placements p
    WHERE p.resource_id = sqlc.arg(resource_id) AND p.environment_id = sqlc.arg(environment_id) AND p.region = sqlc.arg(region)
    UNION
    SELECT p.pending_deployment_id FROM placements p
    WHERE p.resource_id = sqlc.arg(resource_id) AND p.environment_id = sqlc.arg(environment_id) AND p.region = sqlc.arg(region)
) AND d.id IS DISTINCT FROM sqlc.narg(next_deployment_id)::uuid AND d.status <> 'canceled';
