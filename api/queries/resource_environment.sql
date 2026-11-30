-- name: GetResourceEnvironment :one
SELECT * FROM resource_environments
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id);

-- name: ListResourceEnvironments :many
SELECT * FROM resource_environments
WHERE resource_id = ANY(sqlc.arg(resource_ids)::uuid[])
ORDER BY resource_id, environment_id;

-- name: UpsertResourceEnvironment :one
-- A cron job's pause keeps the record of the action that started it; paused_by_audit_id names the
-- action of this write.
INSERT INTO resource_environments (resource_id, environment_id, workspace_id, spec, spec_version, cron_paused_audit_id)
VALUES (sqlc.arg(resource_id), sqlc.arg(environment_id), sqlc.arg(workspace_id), sqlc.arg(spec), sqlc.arg(spec_version),
        CASE WHEN (sqlc.arg(spec)::jsonb -> 'paused') = 'true' THEN sqlc.narg(paused_by_audit_id)::uuid END)
ON CONFLICT (resource_id, environment_id) DO UPDATE
SET spec = EXCLUDED.spec, spec_version = EXCLUDED.spec_version,
    cron_paused_audit_id = CASE WHEN (EXCLUDED.spec -> 'paused') = 'true'
        THEN COALESCE(resource_environments.cron_paused_audit_id, EXCLUDED.cron_paused_audit_id) END,
    revision = resource_environments.revision + 1, updated_at = NOW()
RETURNING *;

-- name: UpdateResourceEnvironmentSpec :execrows
-- A cron job's pause keeps the record of the action that started it, as in UpsertResourceEnvironment.
UPDATE resource_environments
SET spec = sqlc.arg(spec),
    cron_paused_audit_id = CASE WHEN (sqlc.arg(spec)::jsonb -> 'paused') = 'true'
        THEN COALESCE(cron_paused_audit_id, sqlc.narg(paused_by_audit_id)::uuid) END,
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
