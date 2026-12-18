-- name: ReplaceGitHubInstallation :one
-- Moves the organization's installation on the same account, and the sources that read through it,
-- to a reinstalled app's ID. Fails with a unique violation when another organization owns that ID.
UPDATE github_installations
SET id = sqlc.arg(id), account_login = sqlc.arg(account_login)
WHERE org_id = sqlc.arg(org_id) AND lower(account_login) = lower(sqlc.arg(account_login))
RETURNING *;

-- name: LinkGitHubInstallation :one
-- Returns no row when another organization already owns the installation.
INSERT INTO github_installations (id, org_id, account_login)
VALUES (sqlc.arg(id), sqlc.arg(org_id), sqlc.arg(account_login))
ON CONFLICT (id) DO UPDATE
SET account_login = EXCLUDED.account_login
WHERE github_installations.org_id = EXCLUDED.org_id
RETURNING *;

-- name: ListGitHubInstallations :many
SELECT * FROM github_installations
WHERE org_id = $1
ORDER BY created_at, id;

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
-- A NULL auto_deploy keeps the saved setting, or turns it on for a new source.
INSERT INTO github_sources (resource_id, environment_id, installation_id, repository, branch, folder, dockerfile_path,
                            auto_deploy)
VALUES (sqlc.arg(resource_id), sqlc.arg(environment_id), sqlc.arg(installation_id), sqlc.arg(repository),
        sqlc.arg(branch), sqlc.arg(folder), sqlc.narg(dockerfile_path), COALESCE(sqlc.narg(auto_deploy)::boolean, TRUE))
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
-- The sources with auto-deploy on that build the branch of the repository through the installation.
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
INSERT INTO github_sources (resource_id, environment_id, installation_id, repository, branch, folder, dockerfile_path,
                            auto_deploy)
SELECT g.resource_id, sqlc.arg(target_environment_id), g.installation_id, g.repository, g.branch, g.folder,
       g.dockerfile_path, g.auto_deploy
FROM github_sources g
WHERE g.environment_id = sqlc.arg(source_environment_id)
  AND g.resource_id = ANY(sqlc.arg(resource_ids)::uuid[])
ON CONFLICT (resource_id, environment_id) DO NOTHING;
