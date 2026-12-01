-- Cron job runs and attempts.

-- name: GetCronPlacement :one
-- The placement a cron report names, with its resource locked, when the reporting cluster holds it.
SELECT p.id, p.resource_id, p.environment_id, p.cluster_id, p.region, r.type AS resource_type
FROM placements p JOIN resources r ON r.id = p.resource_id
WHERE p.id = sqlc.arg(id) AND p.cluster_id = sqlc.arg(cluster_id)
FOR UPDATE OF r;

-- name: UpsertScheduledCronRun :one
-- Records a report of a scheduled run, keyed by its placement and scheduled time. The outcome only
-- moves forward, so a late running report never replaces a finished one; the row's times and
-- message come from the report that moved it. A report for a time recorded missed turns that row
-- into the run. The version is kept only when it is one of this resource environment's.
WITH old AS (
    SELECT o.outcome FROM cron_runs o
    WHERE o.resource_id = sqlc.arg(resource_id) AND o.environment_id = sqlc.arg(environment_id)
      AND o.cluster_id = sqlc.arg(cluster_id) AND o.scheduled_at = sqlc.arg(scheduled_at) AND o.trigger = 'schedule'
), saved AS (
    INSERT INTO cron_runs (
        resource_id, environment_id, cluster_id, region, deployment_id, job_uid, job_name, trigger,
        scheduled_at, started_at, finished_at, outcome, message
    ) VALUES (
        sqlc.arg(resource_id), sqlc.arg(environment_id), sqlc.arg(cluster_id), sqlc.arg(region),
        (SELECT d.id FROM deployments d WHERE d.id = sqlc.arg(deployment_id)::uuid
            AND d.resource_id = sqlc.arg(resource_id) AND d.environment_id = sqlc.arg(environment_id)),
        sqlc.arg(job_uid)::text, sqlc.arg(job_name), 'schedule', sqlc.arg(scheduled_at), sqlc.narg(started_at),
        sqlc.narg(finished_at), sqlc.arg(outcome), sqlc.arg(message)
    )
    ON CONFLICT (resource_id, environment_id, cluster_id, scheduled_at) WHERE trigger = 'schedule' DO UPDATE SET
        job_uid = COALESCE(cron_runs.job_uid, EXCLUDED.job_uid),
        job_name = EXCLUDED.job_name,
        deployment_id = COALESCE(cron_runs.deployment_id, EXCLUDED.deployment_id),
        missed_reason = NULL,
        blocked_by_run_id = NULL,
        started_at = COALESCE(cron_runs.started_at, EXCLUDED.started_at),
        finished_at = CASE WHEN cron_outcome_rank(EXCLUDED.outcome) > cron_outcome_rank(cron_runs.outcome)
            THEN EXCLUDED.finished_at ELSE cron_runs.finished_at END,
        message = CASE WHEN cron_outcome_rank(EXCLUDED.outcome) > cron_outcome_rank(cron_runs.outcome)
            THEN EXCLUDED.message ELSE cron_runs.message END,
        outcome = CASE WHEN cron_outcome_rank(EXCLUDED.outcome) > cron_outcome_rank(cron_runs.outcome)
            THEN EXCLUDED.outcome ELSE cron_runs.outcome END,
        updated_at = NOW()
    RETURNING id, outcome, canceled_by_audit_id
)
SELECT saved.id, saved.outcome, (saved.canceled_by_audit_id IS NOT NULL)::boolean AS cancel_requested,
       COALESCE((SELECT outcome FROM old), 'pending')::cron_run_outcome AS before,
       NOT EXISTS (SELECT 1 FROM old) AS inserted
FROM saved;

-- name: LockManualCronRun :one
SELECT id, outcome, job_uid FROM cron_runs
WHERE id = sqlc.arg(id) AND resource_id = sqlc.arg(resource_id) AND cluster_id = sqlc.arg(cluster_id)
  AND trigger = 'manual'
FOR UPDATE;

-- name: AdvanceManualCronRun :one
-- Records a report of a Run now request's Job on its pending row, moving the outcome forward only.
UPDATE cron_runs SET
    job_uid = COALESCE(job_uid, sqlc.arg(job_uid)::text),
    job_name = sqlc.arg(job_name),
    deployment_id = COALESCE((SELECT d.id FROM deployments d WHERE d.id = sqlc.arg(deployment_id)::uuid
        AND d.resource_id = cron_runs.resource_id AND d.environment_id = cron_runs.environment_id), deployment_id),
    started_at = COALESCE(started_at, sqlc.narg(started_at)),
    finished_at = CASE WHEN cron_outcome_rank(sqlc.arg(outcome)) > cron_outcome_rank(outcome)
        THEN sqlc.narg(finished_at) ELSE finished_at END,
    message = CASE WHEN cron_outcome_rank(sqlc.arg(outcome)) > cron_outcome_rank(outcome)
        THEN sqlc.arg(message) ELSE message END,
    outcome = CASE WHEN cron_outcome_rank(sqlc.arg(outcome)) > cron_outcome_rank(outcome)
        THEN sqlc.arg(outcome) ELSE outcome END,
    updated_at = NOW()
WHERE cron_runs.id = sqlc.arg(id)
RETURNING cron_runs.outcome;

-- name: UpsertCronRunAttempt :exec
INSERT INTO cron_run_attempts (run_id, pod_uid, pod_name, started_at, finished_at, exit_code, reason)
VALUES (sqlc.arg(run_id), sqlc.arg(pod_uid), sqlc.arg(pod_name), sqlc.narg(started_at),
        sqlc.narg(finished_at), sqlc.narg(exit_code), sqlc.arg(reason))
ON CONFLICT (run_id, pod_uid) DO UPDATE SET
    started_at = COALESCE(cron_run_attempts.started_at, EXCLUDED.started_at),
    finished_at = COALESCE(cron_run_attempts.finished_at, EXCLUDED.finished_at),
    exit_code = COALESCE(cron_run_attempts.exit_code, EXCLUDED.exit_code),
    reason = CASE WHEN cron_run_attempts.finished_at IS NULL THEN EXCLUDED.reason ELSE cron_run_attempts.reason END;

-- name: InsertMissedCronRuns :many
-- Records the scheduled times a placement missed. It skips times already recorded as a run or
-- missed, and times no newer than the keep-th newest finished or missed run, which history pruning
-- has deleted or would delete; at a tie it skips, since pruning may have kept another region's run. A still_running time names the run whose Job was still going, when that
-- run is saved. Returns, per reason, the first and last new time and how many there are.
WITH cutoff AS (
    SELECT (SELECT kept.scheduled_at FROM cron_runs kept
            WHERE kept.resource_id = sqlc.arg(resource_id) AND kept.environment_id = sqlc.arg(environment_id)
              AND kept.outcome IN ('succeeded', 'failed', 'timed_out', 'canceled', 'missed')
            ORDER BY kept.scheduled_at DESC
            OFFSET sqlc.arg(keep)::int - 1 LIMIT 1) AS at
), inserted AS (
INSERT INTO cron_runs (
    resource_id, environment_id, cluster_id, region, trigger, scheduled_at, outcome, missed_reason,
    blocked_by_run_id
)
SELECT sqlc.arg(resource_id), sqlc.arg(environment_id), sqlc.arg(cluster_id), sqlc.arg(region), 'schedule',
       m.scheduled_at, 'missed', m.reason::cron_missed_reason,
       (SELECT b.id FROM cron_runs b
        WHERE b.resource_id = sqlc.arg(resource_id) AND b.environment_id = sqlc.arg(environment_id)
          AND b.cluster_id = sqlc.arg(cluster_id) AND m.reason = 'still_running' AND b.job_name = m.blocked_by
        ORDER BY b.created_at DESC LIMIT 1)
FROM (
    SELECT unnest(sqlc.arg(scheduled_ats)::timestamptz[]) AS scheduled_at,
           unnest(sqlc.arg(reasons)::text[]) AS reason,
           unnest(sqlc.arg(blocked_by_job_names)::text[]) AS blocked_by
) AS m, cutoff
WHERE cutoff.at IS NULL OR m.scheduled_at > cutoff.at
ON CONFLICT (resource_id, environment_id, cluster_id, scheduled_at) WHERE trigger = 'schedule' DO NOTHING
RETURNING scheduled_at, missed_reason
)
SELECT missed_reason::cron_missed_reason AS reason, min(scheduled_at)::timestamptz AS first_at,
       max(scheduled_at)::timestamptz AS last_at, count(*)::int AS missed
FROM inserted
GROUP BY missed_reason
ORDER BY missed_reason;

-- name: SetPlacementCronNextRun :exec
UPDATE placements SET cron_next_run_at = sqlc.narg(next_run_at)
WHERE id = sqlc.arg(id) AND cluster_id = sqlc.arg(cluster_id);

-- name: PruneCronRunHistory :execrows
-- Deletes the cron job's finished and missed runs in the environment past the newest keep of them,
-- except each region's newest run that decided its status.
DELETE FROM cron_runs c
WHERE c.id IN (
    SELECT old.id FROM cron_runs old
    WHERE old.resource_id = sqlc.arg(resource_id) AND old.environment_id = sqlc.arg(environment_id)
      AND old.outcome IN ('succeeded', 'failed', 'timed_out', 'canceled', 'missed')
    ORDER BY old.scheduled_at DESC, old.id DESC
    OFFSET sqlc.arg(keep)::int
)
  AND c.id NOT IN (
    SELECT DISTINCT ON (newest.cluster_id) newest.id FROM cron_runs newest
    WHERE newest.resource_id = sqlc.arg(resource_id) AND newest.environment_id = sqlc.arg(environment_id)
      AND newest.outcome IN ('succeeded', 'failed', 'timed_out')
    ORDER BY newest.cluster_id, newest.finished_at DESC, newest.id DESC
);

-- name: ListCronRuns :many
SELECT * FROM cron_runs
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id)
  AND (sqlc.arg(region)::text = '' OR region = sqlc.arg(region)::text)
  AND (cardinality(sqlc.arg(outcomes)::text[]) = 0 OR outcome::text = ANY(sqlc.arg(outcomes)::text[]))
  AND (sqlc.narg(page_scheduled_at)::timestamptz IS NULL
       OR (scheduled_at, id) < (sqlc.narg(page_scheduled_at)::timestamptz, sqlc.narg(page_id)::uuid))
ORDER BY scheduled_at DESC, id DESC
LIMIT sqlc.arg(row_limit);

-- name: GetCronRun :one
SELECT * FROM cron_runs WHERE id = $1;

-- name: ListCronRunAttempts :many
SELECT * FROM cron_run_attempts
WHERE run_id = ANY(sqlc.arg(run_ids)::uuid[])
ORDER BY run_id, started_at NULLS LAST, pod_name;

-- name: ListCronRegionRuns :many
-- The newest finished run and the running run of each region of the cron jobs.
SELECT DISTINCT ON (resource_id, environment_id, cluster_id, outcome = 'running') *
FROM cron_runs
WHERE resource_id = ANY(sqlc.arg(resource_ids)::uuid[])
  AND outcome IN ('running', 'succeeded', 'failed', 'timed_out')
ORDER BY resource_id, environment_id, cluster_id, outcome = 'running',
         COALESCE(finished_at, started_at, scheduled_at) DESC, id DESC;

-- name: SetCronHeldDeployments :exec
-- Records, from a complete inventory, the deployments each cron placement of the cluster still
-- runs Jobs of; held maps placement IDs to deployment ID lists, and placements it leaves out hold none.
UPDATE placements p
SET cron_held_deployment_ids = ARRAY(
    SELECT jsonb_array_elements_text(COALESCE(sqlc.arg(held)::jsonb -> p.id::text, '[]'::jsonb))::uuid)
WHERE p.cluster_id = sqlc.arg(cluster_id)
  AND (cardinality(p.cron_held_deployment_ids) > 0 OR sqlc.arg(held)::jsonb ? p.id::text);

-- name: ListCronDesiredRuns :many
-- The runs a cron job's placements carry down: Run now requests not yet finished, and running
-- runs whose cancel was requested, each on the cluster that holds its placement.
SELECT c.id, c.region, c.job_uid, c.trigger, c.outcome, c.canceled_by_audit_id FROM cron_runs c
JOIN placements p ON p.resource_id = c.resource_id AND p.environment_id = c.environment_id
    AND p.cluster_id = c.cluster_id AND NOT p.desired_deleted
WHERE c.resource_id = sqlc.arg(resource_id) AND c.environment_id = sqlc.arg(environment_id)
  AND c.outcome IN ('pending', 'running')
  AND (c.trigger = 'manual' OR c.canceled_by_audit_id IS NOT NULL)
ORDER BY c.created_at, c.id;

-- name: CountUnfinishedManualCronRuns :one
SELECT count(*) FROM cron_runs
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id)
  AND region = sqlc.arg(region) AND trigger = 'manual' AND outcome IN ('pending', 'running');

-- name: CreateManualCronRun :one
INSERT INTO cron_runs (resource_id, environment_id, cluster_id, region, trigger, requested_by_audit_id,
                       scheduled_at, outcome)
VALUES (sqlc.arg(resource_id), sqlc.arg(environment_id), sqlc.arg(cluster_id), sqlc.arg(region), 'manual',
        sqlc.arg(requested_by_audit_id), clock_timestamp(), 'pending')
RETURNING *;

-- name: LockCronRun :one
SELECT * FROM cron_runs WHERE id = $1 FOR UPDATE;

-- name: CancelCronRun :one
-- Records a cancel request on an unfinished run; its outcome stays until its cluster reports how
-- the run ended.
UPDATE cron_runs SET canceled_by_audit_id = sqlc.arg(canceled_by_audit_id), updated_at = NOW()
WHERE id = sqlc.arg(id) AND outcome IN ('pending', 'running')
RETURNING *;

-- name: CancelQueuedCronRuns :exec
-- Records a cancel request on every Run now request of the cron job in the environment that has
-- not started.
UPDATE cron_runs SET canceled_by_audit_id = sqlc.arg(canceled_by_audit_id), updated_at = NOW()
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id)
  AND trigger = 'manual' AND outcome = 'pending' AND canceled_by_audit_id IS NULL;

-- name: FinishUnstartedCronRuns :exec
-- Ends the Run now requests a removed placement never started; its cluster no longer runs them.
UPDATE cron_runs c SET outcome = 'canceled', finished_at = clock_timestamp(),
    message = 'the region was removed before the run started', updated_at = NOW()
FROM placements p
WHERE p.id = sqlc.arg(placement_id) AND c.resource_id = p.resource_id
  AND c.environment_id = p.environment_id AND c.cluster_id = p.cluster_id
  AND c.outcome = 'pending' AND c.job_uid IS NULL;

-- name: GetLatestEnvironmentDeployment :one
-- The newest version of the resource in the environment that was not canceled.
SELECT * FROM deployments
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id) AND status <> 'canceled'
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: ListWorkspaceCronRunJobs :many
-- The Job UIDs of the started runs among run_ids that belong to the workspace's resources.
SELECT c.id, c.job_uid::text AS job_uid FROM cron_runs c
JOIN resources r ON r.id = c.resource_id
WHERE c.id = ANY(sqlc.arg(run_ids)::uuid[]) AND r.workspace_id = sqlc.arg(workspace_id)
  AND c.job_uid IS NOT NULL;

-- name: ListCronActivityJobs :many
-- The cron jobs among resource_ids configured in the environment that the caller can read, with the
-- record of their pause, the schedules of the versions placed in the region (every region when
-- region is empty), and the newest succeeded, failed or timed-out run in any region, the nil UUID
-- without one.
SELECT re.resource_id, re.spec, pause.occurred_at AS paused_at, pauser.principal AS paused_by,
       (SELECT COALESCE(jsonb_agg(DISTINCT jsonb_build_object(
                    'schedule', d.spec ->> 'schedule', 'timeZone', COALESCE(d.spec ->> 'timeZone', ''))), '[]')
        FROM placements p JOIN deployments d ON d.id = p.deployment_id
        WHERE p.resource_id = re.resource_id AND p.environment_id = re.environment_id AND NOT p.desired_deleted
          AND (sqlc.arg(region)::text = '' OR p.region = sqlc.arg(region)::text))::jsonb AS placed_schedules,
       COALESCE((SELECT c.id FROM cron_runs c
                 WHERE c.resource_id = re.resource_id AND c.environment_id = re.environment_id
                   AND c.outcome IN ('succeeded', 'failed', 'timed_out')
                 ORDER BY c.finished_at DESC NULLS LAST, c.id DESC
                 LIMIT 1), '00000000-0000-0000-0000-000000000000')::uuid AS last_finished_id
FROM resource_environments re
JOIN resources r ON r.id = re.resource_id
JOIN workspaces w ON w.id = r.workspace_id
LEFT JOIN audit_log pause ON pause.id = re.cron_paused_audit_id
LEFT JOIN audit_principals pauser ON pauser.id = re.cron_paused_audit_id
WHERE re.environment_id = sqlc.arg(environment_id) AND re.resource_id = ANY(sqlc.arg(filter_resource_ids)::uuid[])
  AND r.type = 'cron'
  AND (sqlc.arg(system_read)::bool
       OR w.org_id = ANY(sqlc.arg(organization_ids)::uuid[])
       OR w.id = ANY(sqlc.arg(workspace_ids)::uuid[])
       OR r.id = ANY(sqlc.arg(resource_ids)::uuid[]))
ORDER BY re.resource_id;

-- name: QueryCronRunBuckets :many
-- Summarizes the runs scheduled in [since, until) per cron job and bucket_count equal buckets. The
-- worst run orders failed or timed out first, then succeeded after a retry, pending or running,
-- missed, canceled and succeeded, the newest on a tie.
WITH runs AS (
    SELECT c.id, c.resource_id, c.outcome, c.scheduled_at,
           div(EXTRACT(EPOCH FROM c.scheduled_at - sqlc.arg(since)::timestamptz) * sqlc.arg(bucket_count)::int,
               EXTRACT(EPOCH FROM sqlc.arg(until)::timestamptz - sqlc.arg(since)::timestamptz))::int AS bucket,
           EXTRACT(EPOCH FROM COALESCE(c.finished_at, clock_timestamp()) - c.started_at)::float8 AS seconds,
           c.outcome = 'succeeded' AND count(a.pod_uid) > 1 AS retried
    FROM cron_runs c
    LEFT JOIN cron_run_attempts a ON a.run_id = c.id
    WHERE c.resource_id = ANY(sqlc.arg(resource_ids)::uuid[]) AND c.environment_id = sqlc.arg(environment_id)
      AND (sqlc.arg(region)::text = '' OR c.region = sqlc.arg(region)::text)
      AND c.scheduled_at >= sqlc.arg(since) AND c.scheduled_at < sqlc.arg(until)
    GROUP BY c.id
)
SELECT resource_id, bucket,
       (count(*) FILTER (WHERE outcome = 'succeeded'))::int AS succeeded,
       (count(*) FILTER (WHERE retried))::int AS retried,
       (count(*) FILTER (WHERE outcome = 'failed'))::int AS failed,
       (count(*) FILTER (WHERE outcome = 'timed_out'))::int AS timed_out,
       (count(*) FILTER (WHERE outcome = 'canceled'))::int AS canceled,
       (count(*) FILTER (WHERE outcome = 'missed'))::int AS missed,
       (count(*) FILTER (WHERE outcome IN ('pending', 'running')))::int AS active,
       COALESCE(max(seconds), 0)::float8 AS longest_seconds,
       COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY seconds)
           FILTER (WHERE outcome IN ('succeeded', 'failed', 'timed_out')), max(seconds), 0)::float8 AS median_seconds,
       (array_agg(id ORDER BY CASE
            WHEN outcome IN ('failed', 'timed_out') THEN 5
            WHEN retried THEN 4
            WHEN outcome IN ('pending', 'running') THEN 3
            WHEN outcome = 'missed' THEN 2
            WHEN outcome = 'canceled' THEN 1
            ELSE 0 END DESC, scheduled_at DESC, id DESC))[1]::uuid AS worst_id
FROM runs
GROUP BY resource_id, bucket
ORDER BY resource_id, bucket;

-- name: QueryCronRunStats :many
-- Summarizes the runs scheduled in [since, until) per cron job; longest_finished_id is the nil UUID
-- without a succeeded, failed or timed-out run.
WITH runs AS (
    SELECT c.id, c.resource_id, c.outcome, c.scheduled_at,
           EXTRACT(EPOCH FROM c.finished_at - c.started_at)::float8 AS seconds,
           c.outcome = 'succeeded' AND count(a.pod_uid) > 1 AS retried
    FROM cron_runs c
    LEFT JOIN cron_run_attempts a ON a.run_id = c.id
    WHERE c.resource_id = ANY(sqlc.arg(resource_ids)::uuid[]) AND c.environment_id = sqlc.arg(environment_id)
      AND (sqlc.arg(region)::text = '' OR c.region = sqlc.arg(region)::text)
      AND c.scheduled_at >= sqlc.arg(since) AND c.scheduled_at < sqlc.arg(until)
    GROUP BY c.id
)
SELECT resource_id,
       (count(*) FILTER (WHERE outcome = 'succeeded'))::int AS succeeded,
       (count(*) FILTER (WHERE retried))::int AS retried,
       (count(*) FILTER (WHERE outcome = 'failed'))::int AS failed,
       (count(*) FILTER (WHERE outcome = 'timed_out'))::int AS timed_out,
       (count(*) FILTER (WHERE outcome = 'canceled'))::int AS canceled,
       (count(*) FILTER (WHERE outcome = 'missed'))::int AS missed,
       (count(*) FILTER (WHERE outcome IN ('pending', 'running')))::int AS active,
       COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY seconds)
           FILTER (WHERE outcome IN ('succeeded', 'failed', 'timed_out')), 0)::float8 AS median_seconds,
       COALESCE((array_agg(id ORDER BY seconds DESC, scheduled_at DESC, id DESC)
           FILTER (WHERE outcome IN ('succeeded', 'failed', 'timed_out') AND seconds IS NOT NULL))[1],
           '00000000-0000-0000-0000-000000000000')::uuid AS longest_finished_id
FROM runs
GROUP BY resource_id
ORDER BY resource_id;

-- name: ListCronRunsByID :many
SELECT * FROM cron_runs WHERE id = ANY(sqlc.arg(ids)::uuid[]);
