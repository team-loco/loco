-- name: GetResourceEnvironment :one
SELECT * FROM resource_environments
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id);

-- name: ListResourceEnvironments :many
-- Leaves run out, as NULL: a list of settings reads no variables. ListResourceEnvironmentsWithRun
-- reads them.
SELECT resource_id, environment_id, workspace_id, spec, spec_version, revision, NULL::jsonb AS run,
       run_revision, restart_policy, max_restarts, deploy_timeout_seconds, job_paused_audit_id,
       created_at, updated_at, volume_delete_after
FROM resource_environments
WHERE resource_id = ANY(sqlc.arg(resource_ids)::uuid[])
ORDER BY resource_id, environment_id;

-- name: ListResourceEnvironmentsWithRun :many
SELECT * FROM resource_environments
WHERE resource_id = ANY(sqlc.arg(resource_ids)::uuid[])
ORDER BY resource_id, environment_id;

-- name: UpsertResourceEnvironment :one
-- A job's pause keeps the record of the action that started it; paused_by_audit_id names the
-- action of this write.
INSERT INTO resource_environments (resource_id, environment_id, workspace_id, spec, spec_version, job_paused_audit_id)
VALUES (sqlc.arg(resource_id), sqlc.arg(environment_id), sqlc.arg(workspace_id), sqlc.arg(spec), sqlc.arg(spec_version),
        CASE WHEN (sqlc.arg(spec)::jsonb -> 'paused') = 'true' THEN sqlc.narg(paused_by_audit_id)::uuid END)
ON CONFLICT (resource_id, environment_id) DO UPDATE
SET spec = EXCLUDED.spec, spec_version = EXCLUDED.spec_version,
    job_paused_audit_id = CASE WHEN (EXCLUDED.spec -> 'paused') = 'true'
        THEN COALESCE(resource_environments.job_paused_audit_id, EXCLUDED.job_paused_audit_id) END,
    revision = resource_environments.revision + 1, updated_at = NOW()
RETURNING *;

-- name: UpdateResourceEnvironmentSpec :execrows
-- A job's pause keeps the record of the action that started it, as in UpsertResourceEnvironment.
UPDATE resource_environments
SET spec = sqlc.arg(spec),
    job_paused_audit_id = CASE WHEN (sqlc.arg(spec)::jsonb -> 'paused') = 'true'
        THEN COALESCE(job_paused_audit_id, sqlc.narg(paused_by_audit_id)::uuid) END,
    revision = revision + 1, updated_at = NOW()
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id);

-- name: SetResourceEnvironmentDeployPolicy :execrows
UPDATE resource_environments
SET restart_policy = sqlc.narg(restart_policy),
    max_restarts = sqlc.narg(max_restarts),
    deploy_timeout_seconds = sqlc.narg(deploy_timeout_seconds),
    revision = revision + 1, updated_at = NOW()
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id);

-- name: DeleteResourceEnvironment :execrows
DELETE FROM resource_environments
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id);

-- name: CopyEnvironmentResourceEnvironments :many
-- Copies the settings of every service and job in the source environment into the target where
-- they have none, without the volume they mount. A paused job's pause is recorded by audit_id.
INSERT INTO resource_environments (resource_id, environment_id, workspace_id, spec, spec_version, run,
                                   restart_policy, max_restarts, deploy_timeout_seconds, job_paused_audit_id)
SELECT re.resource_id, sqlc.arg(target_environment_id), re.workspace_id, re.spec, re.spec_version, re.run - 'volume',
       re.restart_policy, re.max_restarts, re.deploy_timeout_seconds,
       CASE WHEN (re.spec -> 'paused') = 'true' THEN sqlc.arg(audit_id)::uuid END
FROM resource_environments re
JOIN resources r ON r.id = re.resource_id
WHERE re.environment_id = sqlc.arg(source_environment_id)
  AND r.type IN ('service', 'job')
ORDER BY re.resource_id
ON CONFLICT (resource_id, environment_id) DO NOTHING
RETURNING resource_id;

-- name: CopyResourceEnvironment :many
-- Copies one service's or job's settings as CopyEnvironmentResourceEnvironments copies each.
INSERT INTO resource_environments (resource_id, environment_id, workspace_id, spec, spec_version, run,
                                   restart_policy, max_restarts, deploy_timeout_seconds, job_paused_audit_id)
SELECT re.resource_id, sqlc.arg(target_environment_id), re.workspace_id, re.spec, re.spec_version, re.run - 'volume',
       re.restart_policy, re.max_restarts, re.deploy_timeout_seconds,
       CASE WHEN (re.spec -> 'paused') = 'true' THEN sqlc.arg(audit_id)::uuid END
FROM resource_environments re
JOIN resources r ON r.id = re.resource_id
WHERE re.environment_id = sqlc.arg(source_environment_id)
  AND re.resource_id = sqlc.arg(resource_id)
  AND r.type IN ('service', 'job')
ON CONFLICT (resource_id, environment_id) DO NOTHING
RETURNING resource_id;

-- name: SetResourceEnvironmentRun :execrows
-- Replaces run and counts the change in run_revision; the same run settings write nothing.
UPDATE resource_environments
SET run = sqlc.arg(run), run_revision = run_revision + 1, updated_at = NOW()
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id)
    AND run IS DISTINCT FROM sqlc.arg(run)::jsonb;

-- name: ListEnvironmentResourceSlugs :many
-- The workspace's resources configured in the environment, only those among resource_ids when it is set.
SELECT r.id, r.slug
FROM resource_environments re
JOIN resources r ON r.id = re.resource_id
WHERE re.environment_id = sqlc.arg(environment_id) AND re.workspace_id = sqlc.arg(workspace_id)
  AND (sqlc.narg(resource_ids)::uuid[] IS NULL OR re.resource_id = ANY(sqlc.narg(resource_ids)::uuid[]));
