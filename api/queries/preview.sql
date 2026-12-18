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
SET base_environment_id = $2, expires_at = GREATEST(expires_at, sqlc.arg(expires_at)::timestamptz), updated_at = NOW()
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

-- name: ListEnvironmentDomainNames :many
-- The domains among the given ones that the environment holds.
SELECT domain FROM resource_domains WHERE environment_id = $1 AND domain = ANY(sqlc.arg(domains)::text[]);

-- name: DeleteSecretsExcept :many
-- Deletes the environment's own secrets whose names are not in keep; bucket keys stay.
DELETE FROM secrets
WHERE environment_id = $1 AND resource_id IS NULL AND name <> ALL(sqlc.arg(keep)::text[])
RETURNING name;
