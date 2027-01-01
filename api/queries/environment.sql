-- name: CreateEnvironment :one
INSERT INTO environments (id, workspace_id, slug, name, description, created_by)
VALUES (sqlc.arg(id), sqlc.arg(workspace_id), sqlc.arg(slug), sqlc.arg(name), sqlc.narg(description),
        sqlc.arg(created_by))
RETURNING *;

-- name: LockEnvironmentForUpdate :one
SELECT * FROM environments WHERE id = $1 FOR UPDATE;

-- name: GetEnvironmentByID :one
SELECT * FROM environments WHERE id = $1;

-- name: GetWorkspaceDefaultEnvironment :one
SELECT * FROM environments WHERE workspace_id = $1 AND kind = 'standard' ORDER BY created_at ASC, id ASC LIMIT 1;

-- name: ListWorkspaceEnvironments :many
SELECT * FROM environments
WHERE workspace_id = $1 AND (sqlc.arg(include_previews)::bool OR kind = 'standard')
ORDER BY created_at ASC, id ASC;

-- name: UpdateEnvironment :one
UPDATE environments
SET name = COALESCE(sqlc.narg('name'), name),
    description = COALESCE(sqlc.narg('description'), description),
    updated_at = NOW()
WHERE id = $1
RETURNING *;

-- name: DeleteEnvironment :exec
DELETE FROM environments WHERE id = $1;

-- name: CountDeployedResourcesByEnvironment :many
-- A resource that left the environment keeps its deployments there and does not count.
SELECT re.environment_id, COUNT(*)::bigint AS resource_count
FROM resource_environments re
WHERE re.environment_id = ANY(sqlc.arg('environment_ids')::uuid[])
  AND EXISTS (
    SELECT 1 FROM deployment_requests dr
    WHERE dr.resource_id = re.resource_id AND dr.environment_id = re.environment_id
  )
GROUP BY re.environment_id;

-- name: BumpEnvironmentRevision :exec
UPDATE environments
SET revision = revision + 1
WHERE id = $1;

-- name: BumpResourceEnvironmentRevisions :exec
UPDATE environments
SET revision = revision + 1
WHERE workspace_id = (SELECT r.workspace_id FROM resources r WHERE r.id = $1);

-- name: LockWorkspaceEnvironments :exec
WITH workspace_lock AS MATERIALIZED (
    SELECT w.id FROM workspaces w WHERE w.id = $1 FOR KEY SHARE OF w
)
SELECT e.id FROM environments e
JOIN workspace_lock w ON w.id = e.workspace_id
ORDER BY e.id
FOR NO KEY UPDATE OF e;

-- name: LockResourceEnvironments :exec
WITH workspace_lock AS MATERIALIZED (
    SELECT w.id FROM workspaces w
    JOIN resources r ON r.workspace_id = w.id
    WHERE r.id = $1
    FOR KEY SHARE OF w
)
SELECT e.id FROM environments e
JOIN workspace_lock w ON w.id = e.workspace_id
ORDER BY e.id
FOR NO KEY UPDATE OF e;

-- name: LockEnvironment :one
WITH workspace_lock AS MATERIALIZED (
    SELECT w.id FROM workspaces w
    JOIN environments e ON e.workspace_id = w.id
    WHERE e.id = $1
    FOR KEY SHARE OF w
)
SELECT e.revision FROM environments e
JOIN workspace_lock w ON w.id = e.workspace_id
WHERE e.id = $1
FOR NO KEY UPDATE OF e;

-- name: DeleteEnvironmentDeployments :exec
DELETE FROM deployment_requests WHERE environment_id = $1;

-- name: MarkEnvironmentPlacementsDeleted :many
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
WHERE environment_id = $1 AND (NOT desired_deleted OR pending_deployment_id IS NOT NULL)
RETURNING id, cluster_id, desired_revision, resource_id;

-- name: ListExpiredPreviews :many
-- The previews expired by now that come after the given one in expiry order.
SELECT environment_id, expires_at FROM preview_environments
WHERE expires_at <= sqlc.arg(now)::timestamptz
  AND (expires_at, environment_id) > (sqlc.arg(after_expires_at)::timestamptz, sqlc.arg(after_id)::uuid)
ORDER BY expires_at, environment_id
LIMIT sqlc.arg(max_previews);

-- name: GetPreview :one
SELECT * FROM preview_environments WHERE environment_id = $1;

-- name: ListEnvironmentActiveBuilds :many
-- The unfinished builds an environment's deploys started.
SELECT id, resource_id FROM builds
WHERE origin_environment_id = $1 AND status IN ('awaiting_upload', 'queued', 'running')
ORDER BY id;

-- name: ListBasePreviews :many
-- The previews that copy an environment.
SELECT e.* FROM environments e
JOIN preview_environments p ON p.environment_id = e.id
WHERE p.base_environment_id = $1
ORDER BY e.id;
