-- Cron job runs, attempts and missed ticks.

-- name: GetCronPlacement :one
-- The placement a cron report names, with its resource locked, when the reporting cluster holds it.
SELECT p.id, p.resource_id, p.environment_id, p.cluster_id, p.region, r.type AS resource_type
FROM placements p JOIN resources r ON r.id = p.resource_id
WHERE p.id = sqlc.arg(id) AND p.cluster_id = sqlc.arg(cluster_id)
FOR UPDATE OF r;

-- name: UpsertScheduledCronRun :one
-- Records a report of a scheduled run, keyed by its Job's UID. The outcome only moves forward, so
-- a late running report never replaces a finished one; the row's times and message come from the
-- report that moved it. The version is kept only when it is one of this resource environment's.
WITH old AS (
    SELECT outcome FROM cron_runs WHERE job_uid = sqlc.arg(job_uid)::text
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
    ON CONFLICT (job_uid) DO UPDATE SET
        started_at = COALESCE(cron_runs.started_at, EXCLUDED.started_at),
        finished_at = CASE WHEN cron_outcome_rank(EXCLUDED.outcome) > cron_outcome_rank(cron_runs.outcome)
            THEN EXCLUDED.finished_at ELSE cron_runs.finished_at END,
        message = CASE WHEN cron_outcome_rank(EXCLUDED.outcome) > cron_outcome_rank(cron_runs.outcome)
            THEN EXCLUDED.message ELSE cron_runs.message END,
        outcome = CASE WHEN cron_outcome_rank(EXCLUDED.outcome) > cron_outcome_rank(cron_runs.outcome)
            THEN EXCLUDED.outcome ELSE cron_runs.outcome END,
        updated_at = NOW()
    WHERE cron_runs.resource_id = EXCLUDED.resource_id AND cron_runs.cluster_id = EXCLUDED.cluster_id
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

-- name: UpsertCronMissedTicks :one
-- Records a missed range, keyed by its start; a range reported again as it grows takes the
-- reported end and count.
INSERT INTO cron_missed_ticks (resource_id, environment_id, cluster_id, region, reason, from_at, to_at, tick_count)
VALUES (sqlc.arg(resource_id), sqlc.arg(environment_id), sqlc.arg(cluster_id), sqlc.arg(region),
        sqlc.arg(reason), sqlc.arg(from_at), sqlc.arg(to_at), sqlc.arg(tick_count))
ON CONFLICT (resource_id, environment_id, cluster_id, reason, from_at) DO UPDATE SET
    to_at = GREATEST(cron_missed_ticks.to_at, EXCLUDED.to_at),
    tick_count = GREATEST(cron_missed_ticks.tick_count, EXCLUDED.tick_count)
RETURNING (xmax = 0)::boolean AS inserted;

-- name: SetPlacementCronNextRun :exec
UPDATE placements SET cron_next_run_at = sqlc.narg(next_run_at)
WHERE id = sqlc.arg(id) AND cluster_id = sqlc.arg(cluster_id);

-- name: PruneCronRunHistory :execrows
-- Deletes the cron job's finished runs in the environment past the newest keep finished ones,
-- except each region's newest run that decided its status.
DELETE FROM cron_runs c
WHERE c.id IN (
    SELECT old.id FROM cron_runs old
    WHERE old.resource_id = sqlc.arg(resource_id) AND old.environment_id = sqlc.arg(environment_id)
      AND old.outcome IN ('succeeded', 'failed', 'timed_out', 'canceled')
    ORDER BY old.scheduled_at DESC, old.id DESC
    OFFSET sqlc.arg(keep)::int
)
  AND c.id NOT IN (
    SELECT DISTINCT ON (newest.cluster_id) newest.id FROM cron_runs newest
    WHERE newest.resource_id = sqlc.arg(resource_id) AND newest.environment_id = sqlc.arg(environment_id)
      AND newest.outcome IN ('succeeded', 'failed', 'timed_out')
    ORDER BY newest.cluster_id, newest.finished_at DESC, newest.id DESC
);

-- name: PruneCronMissedTicks :exec
-- Deletes the cron job's missed ranges in the environment past the newest keep.
DELETE FROM cron_missed_ticks m
WHERE m.id IN (
    SELECT old.id FROM cron_missed_ticks old
    WHERE old.resource_id = sqlc.arg(resource_id) AND old.environment_id = sqlc.arg(environment_id)
    ORDER BY old.to_at DESC, old.id DESC
    OFFSET sqlc.arg(keep)::int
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

-- name: ListCronMissedTicks :many
SELECT * FROM cron_missed_ticks
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id)
  AND (sqlc.narg(page_to_at)::timestamptz IS NULL
       OR (to_at, id) < (sqlc.narg(page_to_at)::timestamptz, sqlc.narg(page_id)::uuid))
ORDER BY to_at DESC, id DESC
LIMIT sqlc.arg(row_limit);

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
-- name: SnapshotDeploymentSecrets :exec
-- Copies the secrets a version reads as they are now.
INSERT INTO deployment_secret_snapshots (deployment_id, name, version, nonce, ciphertext, format_version)
SELECT sqlc.arg(deployment_id), s.name, s.version, s.nonce, s.ciphertext, s.format_version
FROM secrets s
WHERE s.environment_id = sqlc.arg(environment_id) AND s.name = ANY(sqlc.arg(names)::text[]);

-- name: CopyDeploymentSecretSnapshot :exec
-- Copies the secrets a source version read to a version made from it.
INSERT INTO deployment_secret_snapshots (deployment_id, name, version, nonce, ciphertext, format_version)
SELECT sqlc.arg(deployment_id), src.name, src.version, src.nonce, src.ciphertext, src.format_version
FROM deployment_secret_snapshots src
WHERE src.deployment_id = sqlc.arg(source_id);

-- name: ListDeploymentSecretCiphertexts :many
SELECT name, version, nonce, ciphertext, format_version
FROM deployment_secret_snapshots
WHERE deployment_id = $1
ORDER BY name;

-- name: GetLatestEnvironmentDeployment :one
-- The newest version of the resource in the environment that was not canceled.
SELECT * FROM deployments
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id) AND status <> 'canceled'
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: ListEnvironmentSecretSnapshots :many
SELECT s.deployment_id, s.name, s.version, s.nonce, s.ciphertext, s.format_version
FROM deployment_secret_snapshots s
JOIN deployments d ON d.id = s.deployment_id
WHERE d.environment_id = $1
ORDER BY s.deployment_id, s.name;

-- name: ReencryptSecretSnapshots :execrows
UPDATE deployment_secret_snapshots s
SET nonce = v.nonce, ciphertext = v.ciphertext
FROM (
    SELECT unnest(sqlc.arg(deployment_ids)::uuid[]) AS deployment_id,
           unnest(sqlc.arg(names)::text[]) AS name,
           unnest(sqlc.arg(nonces)::bytea[]) AS nonce,
           unnest(sqlc.arg(ciphertexts)::bytea[]) AS ciphertext
) AS v
WHERE s.deployment_id = v.deployment_id AND s.name = v.name;

-- name: ListWorkspaceCronRunJobs :many
-- The Job UIDs of the started runs among run_ids that belong to the workspace's resources.
SELECT c.id, c.job_uid::text AS job_uid FROM cron_runs c
JOIN resources r ON r.id = c.resource_id
WHERE c.id = ANY(sqlc.arg(run_ids)::uuid[]) AND r.workspace_id = sqlc.arg(workspace_id)
  AND c.job_uid IS NOT NULL;
