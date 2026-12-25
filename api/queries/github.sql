-- name: ReplaceGitHubInstallation :one
-- Moves the organization's installation on the same account, and the sources that read through it,
-- to a reinstalled app's ID.
UPDATE github_installations
SET id = sqlc.arg(id), account_login = sqlc.arg(account_login)
WHERE org_id = sqlc.arg(org_id) AND lower(account_login) = lower(sqlc.arg(account_login))
RETURNING *;

-- name: LinkGitHubInstallation :one
INSERT INTO github_installations (id, org_id, account_login)
VALUES (sqlc.arg(id), sqlc.arg(org_id), sqlc.arg(account_login))
ON CONFLICT (org_id, id) DO UPDATE
SET account_login = EXCLUDED.account_login
RETURNING *;

-- name: ListGitHubInstallations :many
SELECT * FROM github_installations
WHERE org_id = $1
ORDER BY created_at, id;

-- name: LockGitHubInstallation :one
-- Holds the organization's connection against new sources until the transaction ends.
SELECT * FROM github_installations
WHERE id = sqlc.arg(id) AND org_id = sqlc.arg(org_id)
FOR UPDATE;

-- name: DeleteGitHubInstallation :exec
DELETE FROM github_installations
WHERE id = sqlc.arg(id) AND org_id = sqlc.arg(org_id);

-- name: DeleteGitHubInstallationSources :many
-- Removes the sources that read through the organization's connection and moves their resource
-- environments' revisions on.
WITH removed AS (
    DELETE FROM github_sources
    WHERE org_id = sqlc.arg(org_id) AND installation_id = sqlc.arg(installation_id)
    RETURNING *
)
UPDATE resource_environments re
SET revision = re.revision + 1, updated_at = NOW()
FROM removed
WHERE re.resource_id = removed.resource_id AND re.environment_id = removed.environment_id
RETURNING re.resource_id, re.environment_id, re.workspace_id, removed.repository, removed.branch,
          removed.folder, removed.dockerfile_path, removed.auto_deploy;

-- name: ListGitHubInstallationSources :many
-- The services and jobs that build through the organization's connection, among those in the given
-- workspaces or with the given IDs.
SELECT r.id AS resource_id, r.name AS resource_name, r.type AS resource_type, w.name AS workspace_name,
       e.id AS environment_id, e.name AS environment_name, s.repository
FROM github_sources s
JOIN resources r ON r.id = s.resource_id
JOIN workspaces w ON w.id = r.workspace_id
JOIN environments e ON e.id = s.environment_id
WHERE s.org_id = sqlc.arg(org_id) AND s.installation_id = sqlc.arg(installation_id)
  AND (sqlc.arg(all_workspaces)::bool
       OR w.id = ANY(sqlc.arg(workspace_ids)::uuid[])
       OR r.id = ANY(sqlc.arg(resource_ids)::uuid[]))
ORDER BY w.name, r.name, e.name, r.id, e.id
LIMIT sqlc.arg(row_limit);

-- name: CountGitHubInstallationSources :one
SELECT COUNT(*) FROM github_sources
WHERE org_id = sqlc.arg(org_id) AND installation_id = sqlc.arg(installation_id);

-- name: BuildReadsThroughInstallation :one
-- Whether the organization of the build's resource is connected to the installation.
SELECT EXISTS (
    SELECT 1 FROM builds b
    JOIN resources r ON r.id = b.resource_id
    JOIN workspaces w ON w.id = r.workspace_id
    JOIN github_installations i ON i.org_id = w.org_id AND i.id = sqlc.arg(installation_id)
    WHERE b.id = sqlc.arg(build_id)
);

-- name: GetGitHubInstallation :one
SELECT * FROM github_installations
WHERE id = sqlc.arg(id) AND org_id = sqlc.arg(org_id);

-- name: GetGitHubInstallationForAccount :one
SELECT id FROM github_installations
WHERE org_id = sqlc.arg(org_id) AND lower(account_login) = lower(sqlc.arg(account_login));

-- name: GetGitHubSource :one
SELECT * FROM github_sources
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id);

-- name: UpsertGitHubSource :one
-- A NULL auto_deploy keeps the saved setting, or turns it on for a new source. The source reads
-- through the connection of its resource's organization, and fails without one.
INSERT INTO github_sources (resource_id, environment_id, org_id, installation_id, repository, branch, folder,
                            dockerfile_path, auto_deploy)
SELECT r.id, sqlc.arg(environment_id), w.org_id, sqlc.arg(installation_id), sqlc.arg(repository),
       sqlc.arg(branch), sqlc.arg(folder), sqlc.narg(dockerfile_path), COALESCE(sqlc.narg(auto_deploy)::boolean, TRUE)
FROM resources r
JOIN workspaces w ON w.id = r.workspace_id
WHERE r.id = sqlc.arg(resource_id)
ON CONFLICT (resource_id, environment_id) DO UPDATE
SET installation_id = EXCLUDED.installation_id,
    repository = EXCLUDED.repository,
    branch = EXCLUDED.branch,
    folder = EXCLUDED.folder,
    dockerfile_path = EXCLUDED.dockerfile_path,
    auto_deploy = COALESCE(sqlc.narg(auto_deploy)::boolean, github_sources.auto_deploy)
RETURNING *;

-- name: DeleteGitHubSource :execrows
DELETE FROM github_sources
WHERE resource_id = sqlc.arg(resource_id) AND environment_id = sqlc.arg(environment_id);

-- name: BumpResourceEnvironmentRevisionIf :one
-- Returns no row when the resource has no configuration in the environment or its revision moved.
UPDATE resource_environments
SET revision = revision + 1, updated_at = NOW()
WHERE resource_id = sqlc.arg(resource_id)
  AND environment_id = sqlc.arg(environment_id)
  AND revision = sqlc.arg(revision)
RETURNING revision;

-- name: ListEnvironmentGitHubSources :many
SELECT * FROM github_sources
WHERE resource_id = ANY(sqlc.arg(resource_ids)::uuid[]) AND environment_id = sqlc.arg(environment_id);

-- name: ListGitHubPushSources :many
-- The sources of every connected organization with auto-deploy on that build the branch of the
-- repository through the installation.
SELECT * FROM github_sources
WHERE installation_id = sqlc.arg(installation_id)
  AND lower(repository) = lower(sqlc.arg(repository))
  AND branch = sqlc.arg(branch)
  AND auto_deploy
ORDER BY resource_id, environment_id;

-- name: RecordGitHubDelivery :execrows
-- Affects no row when the delivery was recorded before.
INSERT INTO github_deliveries (id) VALUES (sqlc.arg(id))
ON CONFLICT (id) DO NOTHING;

-- name: DeleteGitHubDeliveriesBefore :execrows
DELETE FROM github_deliveries
WHERE created_at < sqlc.arg(cutoff);

-- name: CopyGitHubSources :exec
-- Copies the source environment's GitHub sources of the resources into the target as they are.
INSERT INTO github_sources (resource_id, environment_id, org_id, installation_id, repository, branch, folder,
                            dockerfile_path, auto_deploy)
SELECT g.resource_id, sqlc.arg(target_environment_id), g.org_id, g.installation_id, g.repository, g.branch, g.folder,
       g.dockerfile_path, g.auto_deploy
FROM github_sources g
WHERE g.environment_id = sqlc.arg(source_environment_id)
  AND g.resource_id = ANY(sqlc.arg(resource_ids)::uuid[])
ON CONFLICT (resource_id, environment_id) DO NOTHING;
