-- name: CreatePreviewEnvironment :one
INSERT INTO environments (workspace_id, slug, name, description, created_by, kind)
VALUES ($1, $2, $3, '', $4, 'preview')
RETURNING *;

-- name: InsertPreview :one
INSERT INTO preview_environments (
    environment_id, workspace_id, base_environment_id, repository, git_ref, pull_request, expires_at
)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: RefreshPreview :one
UPDATE preview_environments
SET base_environment_id = $2, git_ref = $3, expires_at = GREATEST(expires_at, sqlc.arg(expires_at)::timestamptz), updated_at = NOW()
WHERE environment_id = $1
RETURNING *;

-- name: ExtendPreview :one
UPDATE preview_environments
SET expires_at = GREATEST(expires_at, sqlc.arg(expires_at)::timestamptz), updated_at = NOW()
WHERE environment_id = $1
RETURNING *;

-- name: CountWorkspacePreviews :one
SELECT COUNT(*) FROM environments WHERE workspace_id = $1 AND kind = 'preview';

-- name: ListWorkspacePreviews :many
SELECT sqlc.embed(p), e.slug, base.slug AS base_slug
FROM preview_environments p
JOIN environments e ON e.id = p.environment_id
JOIN environments base ON base.id = p.base_environment_id
WHERE p.workspace_id = $1
ORDER BY p.expires_at, p.environment_id;

-- name: GetEnvironmentBySlug :one
SELECT * FROM environments WHERE workspace_id = $1 AND slug = $2;

-- name: ListPullRequestOrgs :many
-- The organizations connected to the installation that preview the pull request's repository or
-- have previews of the pull request.
SELECT s.org_id FROM github_sources s
JOIN environments e ON e.id = s.environment_id
WHERE s.installation_id = sqlc.arg(installation_id)
  AND lower(s.repository) = lower(sqlc.arg(repository))
  AND e.kind = 'standard'
UNION
SELECT i.org_id FROM preview_environments p
JOIN workspaces w ON w.id = p.workspace_id
JOIN github_installations i ON i.org_id = w.org_id AND i.id = sqlc.arg(installation_id)
WHERE lower(p.repository) = lower(sqlc.arg(repository)) AND p.pull_request = sqlc.arg(pull_request)::int
ORDER BY org_id;

-- name: ListPullRequestPreviews :many
-- The previews of the pull request in the organization's workspaces; none when the organization is
-- not connected to the installation.
SELECT p.environment_id, p.workspace_id FROM preview_environments p
JOIN workspaces w ON w.id = p.workspace_id
JOIN github_installations i ON i.org_id = w.org_id AND i.id = sqlc.arg(installation_id)
WHERE w.org_id = sqlc.arg(org_id)
  AND lower(p.repository) = lower(sqlc.arg(repository)) AND p.pull_request = sqlc.arg(pull_request)::int
ORDER BY p.environment_id;

-- name: ListPreviewWorkspaces :many
-- The organization's standard environments that build a service or job from the repository through
-- the installation, by workspace and slug: a pull request of the repository makes a preview in each
-- workspace whose environment is the previews block's base.
SELECT DISTINCT e.workspace_id, e.slug
FROM github_sources s
JOIN environments e ON e.id = s.environment_id
WHERE s.org_id = sqlc.arg(org_id)
  AND s.installation_id = sqlc.arg(installation_id)
  AND lower(s.repository) = lower(sqlc.arg(repository))
  AND e.kind = 'standard'
ORDER BY e.workspace_id, e.slug;

-- name: LockPullRequestPreviews :exec
-- Held for the session: a pull request's preview update spans transactions and GitHub calls.
SELECT pg_advisory_lock(sqlc.arg(class)::int, hashtext(sqlc.arg(key)::text));

-- name: ListEnvironmentDomainNames :many
-- The domains among the given ones that the environment holds.
SELECT domain FROM resource_domains WHERE environment_id = $1 AND domain = ANY(sqlc.arg(domains)::text[]);

-- name: DeleteSecretsExcept :many
-- Deletes the environment's own secrets whose names are not in keep; bucket keys stay.
DELETE FROM secrets
WHERE environment_id = $1 AND resource_id IS NULL AND name <> ALL(sqlc.arg(keep)::text[])
RETURNING name;
