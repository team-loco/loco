-- name: CreateOrg :one
INSERT INTO organizations (name, created_by)
VALUES ($1, $2)
RETURNING *;

-- name: LockOrgForUpdate :one
SELECT * FROM organizations WHERE id = $1 FOR UPDATE;

-- name: GetOrgByID :one
SELECT * FROM organizations WHERE id = $1;

-- name: ListOrgsForUser :many
SELECT sqlc.embed(o),
  (SELECT COUNT(*) FROM workspaces w WHERE w.org_id = o.id) AS workspace_count,
  (SELECT COUNT(DISTINCT us.user_id) FROM user_scopes us
   WHERE us.entity_type = 'organization' AND us.entity_id = o.id) AS member_count,
  (SELECT array_agg(us.scope ORDER BY us.scope)::text[] FROM user_scopes us
   WHERE us.user_id = $1 AND us.entity_type = 'organization' AND us.entity_id = o.id) AS scopes
FROM organizations o
WHERE EXISTS (
    SELECT 1 FROM user_scopes us
    WHERE us.user_id = $1
      AND us.entity_type = 'organization'
      AND us.entity_id = o.id
  )
  AND (sqlc.arg('name')::text = '' OR lower(o.name) = lower(sqlc.arg('name')))
  AND (sqlc.narg('page_token')::text IS NULL
       OR (o.created_at, o.id) < (
         sqlc.narg('page_created_at')::timestamptz,
         sqlc.narg('page_token')::uuid
       ))
ORDER BY o.created_at DESC, o.id DESC
LIMIT $2;

-- name: ListOrgSummariesByIDs :many
SELECT sqlc.embed(o),
  (SELECT COUNT(*) FROM workspaces w WHERE w.org_id = o.id) AS workspace_count,
  (SELECT COUNT(DISTINCT us.user_id) FROM user_scopes us
   WHERE us.entity_type = 'organization' AND us.entity_id = o.id) AS member_count,
  (SELECT COUNT(*) FROM resources r JOIN workspaces w ON w.id = r.workspace_id
   WHERE w.org_id = o.id) AS resource_count
FROM organizations o
WHERE o.id = ANY(@org_ids::uuid[]);

-- name: ListOrgAdmins :many
SELECT us.entity_id AS org_id, u.id, u.email, u.name, u.avatar_url
FROM user_scopes us
JOIN users u ON u.id = us.user_id
WHERE us.entity_type = 'organization' AND us.scope = 'admin' AND us.entity_id = ANY(@org_ids::uuid[])
ORDER BY lower(COALESCE(NULLIF(u.name, ''), u.email)), u.id;

-- name: CountOrgsForUser :one
SELECT COUNT(*) FROM (
  SELECT 1 FROM user_scopes us
  JOIN organizations o ON o.id = us.entity_id
  WHERE us.user_id = $1 AND us.entity_type = 'organization'
    AND (sqlc.arg('name')::text = '' OR lower(o.name) = lower(sqlc.arg('name')))
  GROUP BY us.entity_id
  LIMIT $2
) capped;

-- name: UpdateOrgName :one
UPDATE organizations
SET name = $2, updated_at = NOW()
WHERE id = $1
RETURNING *;

-- name: LockOrgForDeletion :exec
SELECT id FROM organizations WHERE id = $1 FOR UPDATE;

-- name: LockOrgWorkspacesForDeletion :exec
SELECT id FROM workspaces WHERE org_id = $1 ORDER BY id FOR UPDATE;

-- name: DeleteOrg :exec
DELETE FROM organizations WHERE id = $1;

-- name: OrgHasWorkspacesWithResources :one
SELECT EXISTS(
  SELECT 1 FROM workspaces w
  WHERE w.org_id = $1
  AND EXISTS(
    SELECT 1 FROM resources r WHERE r.workspace_id = w.id
  )
) as has_resources_in_workspaces;

-- name: ListOrgMembersWithDetails :many
WITH member_scopes AS (
  SELECT
    us.user_id,
    array_agg(us.scope ORDER BY us.scope)::text[] AS scopes,
    MIN(us.created_at)::timestamptz AS joined_at
  FROM user_scopes us
  WHERE us.entity_type = 'organization' AND us.entity_id = $1
  GROUP BY us.user_id
)
SELECT u.id, u.email, u.name, u.avatar_url, ms.scopes, ms.joined_at, i.last_login_at
FROM member_scopes ms
JOIN users u ON u.id = ms.user_id
LEFT JOIN identities i ON i.user_id = u.id
WHERE (sqlc.narg('page_token')::text IS NULL
       OR (ms.joined_at, ms.user_id) < (
         sqlc.narg('page_created_at')::timestamptz,
         sqlc.narg('page_token')::uuid
       ))
ORDER BY ms.joined_at DESC, ms.user_id DESC
LIMIT $2;

-- name: IsOrgMember :one
SELECT EXISTS (
  SELECT 1 FROM user_scopes us
  WHERE us.user_id = sqlc.arg('user_id')
    AND us.entity_type = 'organization'
    AND us.entity_id = sqlc.arg('org_id')
) AS is_member;

-- name: IsOrgMemberEmail :one
SELECT EXISTS (
  SELECT 1 FROM user_scopes us
  JOIN users u ON u.id = us.user_id
  WHERE us.entity_type = 'organization'
    AND us.entity_id = sqlc.arg('org_id')
    AND lower(u.email) = lower(sqlc.arg('email'))
) AS is_member;

-- name: LockUserForMembership :one
SELECT id FROM users WHERE id = $1 FOR UPDATE;

-- name: RemoveOrgMember :execrows
DELETE FROM user_scopes us
WHERE us.user_id = sqlc.arg('user_id')
  AND (
    (us.entity_type = 'organization' AND us.entity_id = sqlc.arg('org_id'))
    OR (us.entity_type = 'workspace' AND us.entity_id IN (
      SELECT w.id FROM workspaces w WHERE w.org_id = sqlc.arg('org_id')
    ))
    OR (us.entity_type = 'resource' AND us.entity_id IN (
      SELECT r.id FROM resources r JOIN workspaces w ON w.id = r.workspace_id WHERE w.org_id = sqlc.arg('org_id')
    ))
  );

-- name: LockOrgForSuspension :one
SELECT * FROM organizations WHERE id = $1 FOR UPDATE;

-- name: LockOrgResources :exec
SELECT r.id FROM resources r
JOIN workspaces w ON w.id = r.workspace_id
WHERE w.org_id = $1
ORDER BY r.id
FOR UPDATE OF r;

-- name: SuspendOrg :one
UPDATE organizations
SET suspended_at = NOW(), suspension_reason = sqlc.arg(reason), updated_at = NOW()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: ResumeOrg :one
UPDATE organizations
SET suspended_at = NULL, suspension_reason = NULL, updated_at = NOW()
WHERE id = $1
RETURNING *;

-- name: LockWorkspaceOrganization :exec
SELECT o.id
FROM organizations o
JOIN workspaces w ON w.org_id = o.id
WHERE w.id = $1
FOR SHARE OF o;

-- name: LockResourceOrganization :one
SELECT o.suspension_reason
FROM organizations o
JOIN workspaces w ON w.org_id = o.id
JOIN resources r ON r.workspace_id = w.id
WHERE r.id = $1
FOR SHARE OF o;

-- name: GetResourceOrganizationSuspension :one
SELECT o.suspension_reason
FROM organizations o
JOIN workspaces w ON w.org_id = o.id
JOIN resources r ON r.workspace_id = w.id
WHERE r.id = $1;

-- name: LockOrgForMembership :one
SELECT id FROM organizations WHERE id = $1 FOR UPDATE;

-- name: LockUserAdminOrganizations :many
SELECT o.id, o.name
FROM organizations o
JOIN user_scopes s ON s.entity_type = 'organization' AND s.entity_id = o.id
WHERE s.user_id = $1 AND s.scope = 'admin'
ORDER BY o.id
FOR UPDATE OF o;

-- name: OrgAdminHasNoActiveSuccessor :one
SELECT EXISTS (
    SELECT 1 FROM user_scopes s
    WHERE s.entity_type = 'organization' AND s.entity_id = sqlc.arg('org_id')
      AND s.scope = 'admin' AND s.user_id = sqlc.arg('user_id')
      AND NOT EXISTS (
          SELECT 1 FROM user_scopes other JOIN users other_user ON other_user.id = other.user_id
          WHERE other.entity_type = 'organization' AND other.entity_id = s.entity_id
            AND other.scope = 'admin' AND other.user_id <> s.user_id AND other_user.status = 'active'
      )
) AS has_no_active_successor;

-- name: ListOrgMembersByUserIDs :many
WITH member_scopes AS (
  SELECT
    us.user_id,
    array_agg(us.scope ORDER BY us.scope)::text[] AS scopes,
    MIN(us.created_at)::timestamptz AS joined_at
  FROM user_scopes us
  WHERE us.entity_type = 'organization' AND us.entity_id = sqlc.arg('org_id')
    AND us.user_id = ANY(sqlc.arg('user_ids')::uuid[])
  GROUP BY us.user_id
)
SELECT u.id, u.email, u.name, u.avatar_url, ms.scopes, ms.joined_at, i.last_login_at
FROM member_scopes ms
JOIN users u ON u.id = ms.user_id
LEFT JOIN identities i ON i.user_id = u.id;

-- name: ListMemberWorkspaceScopes :many
SELECT us.user_id, w.id AS workspace_id, w.name AS workspace_name,
  array_agg(us.scope ORDER BY us.scope)::text[] AS scopes
FROM user_scopes us
JOIN workspaces w ON w.id = us.entity_id
WHERE us.entity_type = 'workspace' AND w.org_id = sqlc.arg('org_id')
  AND us.user_id = ANY(sqlc.arg('user_ids')::uuid[])
GROUP BY us.user_id, w.id, w.name
ORDER BY w.name, w.id;

-- name: CountOrgPeopleByWorkspace :many
WITH members AS (
  SELECT us.user_id, bool_or(us.scope = 'admin') AS admin
  FROM user_scopes us
  WHERE us.entity_type = 'organization' AND us.entity_id = sqlc.arg('org_id')
  GROUP BY us.user_id
)
SELECT w.id AS workspace_id,
  ((SELECT COUNT(*) FROM members WHERE admin) + COUNT(DISTINCT s.user_id))::bigint AS member_count
FROM workspaces w
LEFT JOIN user_scopes s ON s.entity_type = 'workspace' AND s.entity_id = w.id
  AND s.user_id IN (SELECT m.user_id FROM members m WHERE NOT m.admin)
WHERE w.org_id = sqlc.arg('org_id')
GROUP BY w.id;
