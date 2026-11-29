-- name: InsertAuditRecord :one
INSERT INTO audit_log (
    id, action, outcome, outcome_reason, org_id, workspace_id, resource_id, environment_id,
    target_type, target_id, target_name, principal_type, principal_id, principal_name, principal_email,
    credential_type, credential_id, credential_name, token_owner_type, token_owner_id, acted_as_operator,
    client_ip, user_agent, request_id, traceparent, changes, data
) VALUES (
    COALESCE(sqlc.narg('id')::uuid, uuidv7()), sqlc.arg('action'), sqlc.arg('outcome'), sqlc.narg('outcome_reason'), sqlc.narg('org_id'),
    sqlc.narg('workspace_id'), sqlc.narg('resource_id'), sqlc.narg('environment_id'),
    sqlc.narg('target_type'), sqlc.narg('target_id'), sqlc.arg('target_name'),
    sqlc.arg('principal_type'), sqlc.narg('principal_id'), sqlc.arg('principal_name'), sqlc.arg('principal_email'),
    sqlc.arg('credential_type'), sqlc.narg('credential_id'), sqlc.arg('credential_name'),
    sqlc.narg('token_owner_type'), sqlc.narg('token_owner_id'), sqlc.arg('acted_as_operator'),
    sqlc.narg('client_ip'), sqlc.arg('user_agent'), sqlc.narg('request_id'), sqlc.narg('traceparent'),
    sqlc.arg('changes'), sqlc.arg('data')
)
RETURNING id;

-- name: GetAuditUser :one
SELECT name, email FROM users WHERE id = $1;

-- name: GetAuditTokenName :one
SELECT name FROM api_tokens WHERE id = $1;

-- name: ListClusterAuditRecords :many
SELECT * FROM audit_log
WHERE target_type = 'cluster' AND target_id = sqlc.arg(cluster_id)
ORDER BY seq DESC
LIMIT sqlc.arg(row_limit);

-- name: GetAuditTargetName :one
-- The current name of an action's target, or '' when it has none or no longer exists.
SELECT COALESCE(CASE sqlc.arg(target_type)::text
    WHEN 'organization' THEN (SELECT name FROM organizations WHERE id = sqlc.arg(target_id)::uuid)
    WHEN 'workspace' THEN (SELECT name FROM workspaces WHERE id = sqlc.arg(target_id)::uuid)
    WHEN 'environment' THEN (SELECT name FROM environments WHERE id = sqlc.arg(target_id)::uuid)
    WHEN 'resource' THEN (SELECT name FROM resources WHERE id = sqlc.arg(target_id)::uuid)
    WHEN 'domain' THEN (SELECT domain FROM resource_domains WHERE id = sqlc.arg(target_id)::uuid)
    WHEN 'webhook' THEN (SELECT name FROM webhooks WHERE id = sqlc.arg(target_id)::uuid)
    WHEN 'invitation' THEN (SELECT email FROM invitations WHERE id = sqlc.arg(target_id)::uuid)
    WHEN 'cluster' THEN (SELECT name FROM clusters WHERE id = sqlc.arg(target_id)::uuid)
    WHEN 'user' THEN (SELECT email FROM users WHERE id = sqlc.arg(target_id)::uuid)
    WHEN 'token' THEN (SELECT name FROM api_tokens WHERE id = sqlc.arg(target_id)::uuid)
END, '')::text AS name;

-- name: ExpireAuditRecords :one
-- Returns the last seq examined and the number of records deleted.
SELECT audit_log_expire(sqlc.arg('cutoff'), sqlc.arg('after_seq'), sqlc.arg('batch_size'))::bigint[] AS result;

-- name: ListAuditPrincipals :many
SELECT id, principal FROM audit_principals WHERE id = ANY(sqlc.arg(ids)::uuid[]);

-- name: FoldDeniedAuditRecord :execrows
-- Counts a repeat on the principal's denied record of the same action and target from the last minute.
UPDATE audit_log SET repeat_count = repeat_count + 1
WHERE seq = (
    SELECT denied.seq FROM audit_log denied
    WHERE denied.outcome = 'denied' AND denied.principal_id = sqlc.arg(principal_id)
        AND denied.action = sqlc.arg(action) AND denied.occurred_at > now() - interval '1 minute'
        AND denied.target_type IS NOT DISTINCT FROM sqlc.narg(target_type)::text
        AND denied.target_id IS NOT DISTINCT FROM sqlc.narg(target_id)::uuid
    ORDER BY denied.occurred_at DESC
    LIMIT 1
);

-- name: LockDeniedAuditKey :exec
SELECT pg_advisory_xact_lock(sqlc.arg(class)::int, hashtext(sqlc.arg(key)::text));

-- name: GetDeniedTargetName :one
-- The name a denied record's target goes by: a user's email, another entity's name.
SELECT COALESCE(CASE sqlc.arg(target_type)::text
    WHEN 'resource' THEN (SELECT name FROM resources WHERE id = sqlc.arg(target_id)::uuid)
    WHEN 'workspace' THEN (SELECT name FROM workspaces WHERE id = sqlc.arg(target_id)::uuid)
    WHEN 'organization' THEN (SELECT name FROM organizations WHERE id = sqlc.arg(target_id)::uuid)
    WHEN 'user' THEN (SELECT email FROM users WHERE id = sqlc.arg(target_id)::uuid)
END, '')::text AS name;
