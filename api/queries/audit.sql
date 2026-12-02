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

-- name: ListAuditRecords :many
-- The records the filters select, newest first. A record stores the organization of its subject, so
-- the organization's name comes from it, or from the name a record about a deleted one holds.
SELECT sqlc.embed(a), COALESCE(o.name, CASE WHEN a.target_type = 'organization' THEN a.data->>'name' END, '')::text AS org_name
FROM audit_log a
LEFT JOIN organizations o ON o.id = a.org_id
WHERE (sqlc.narg('org_id')::uuid IS NULL OR a.org_id = sqlc.narg('org_id')::uuid)
    AND (NOT sqlc.arg('installation_only')::bool OR a.org_id IS NULL)
    AND (cardinality(sqlc.arg('actions')::text[]) = 0 OR a.action = ANY(sqlc.arg('actions')::text[]))
    AND (sqlc.narg('workspace_id')::uuid IS NULL OR a.workspace_id = sqlc.narg('workspace_id')::uuid OR a.workspace_id IS NULL)
    AND (sqlc.narg('resource_id')::uuid IS NULL OR a.resource_id = sqlc.narg('resource_id')::uuid)
    AND (sqlc.narg('environment_id')::uuid IS NULL OR a.environment_id = sqlc.narg('environment_id')::uuid)
    AND (sqlc.narg('actor_id')::uuid IS NULL OR a.principal_id = sqlc.narg('actor_id')::uuid)
    AND (sqlc.narg('actor_type')::text IS NULL OR a.principal_type::text = sqlc.narg('actor_type')::text)
    AND (sqlc.narg('start_time')::timestamptz IS NULL OR a.occurred_at >= sqlc.narg('start_time')::timestamptz)
    AND (sqlc.narg('end_time')::timestamptz IS NULL OR a.occurred_at < sqlc.narg('end_time')::timestamptz)
    AND (sqlc.narg('after_position')::bigint IS NULL OR a.stream_position > sqlc.narg('after_position')::bigint)
    AND (sqlc.narg('before_seq')::bigint IS NULL OR a.seq < sqlc.narg('before_seq')::bigint)
ORDER BY a.seq DESC
LIMIT sqlc.arg('row_limit');

-- name: StreamAuditRecords :many
-- The published records after after_position that the filters select, in stream order.
SELECT sqlc.embed(a), COALESCE(o.name, CASE WHEN a.target_type = 'organization' THEN a.data->>'name' END, '')::text AS org_name
FROM audit_log a
LEFT JOIN organizations o ON o.id = a.org_id
WHERE (sqlc.narg('org_id')::uuid IS NULL OR a.org_id = sqlc.narg('org_id')::uuid)
    AND (NOT sqlc.arg('installation_only')::bool OR a.org_id IS NULL)
    AND (cardinality(sqlc.arg('actions')::text[]) = 0 OR a.action = ANY(sqlc.arg('actions')::text[]))
    AND (sqlc.narg('workspace_id')::uuid IS NULL OR a.workspace_id = sqlc.narg('workspace_id')::uuid OR a.workspace_id IS NULL)
    AND (sqlc.narg('resource_id')::uuid IS NULL OR a.resource_id = sqlc.narg('resource_id')::uuid)
    AND (sqlc.narg('environment_id')::uuid IS NULL OR a.environment_id = sqlc.narg('environment_id')::uuid)
    AND (sqlc.narg('actor_id')::uuid IS NULL OR a.principal_id = sqlc.narg('actor_id')::uuid)
    AND (sqlc.narg('actor_type')::text IS NULL OR a.principal_type::text = sqlc.narg('actor_type')::text)
    AND (sqlc.narg('start_time')::timestamptz IS NULL OR a.occurred_at >= sqlc.narg('start_time')::timestamptz)
    AND (sqlc.narg('end_time')::timestamptz IS NULL OR a.occurred_at < sqlc.narg('end_time')::timestamptz)
    AND (sqlc.narg('after_position')::bigint IS NULL OR a.stream_position > sqlc.narg('after_position')::bigint)
ORDER BY a.stream_position
LIMIT sqlc.arg('row_limit');

-- name: CountAuditRecords :one
-- Counts the records the filters select, at most row_limit of them.
SELECT count(*) FROM (
    SELECT 1 FROM audit_log a
    WHERE (sqlc.narg('org_id')::uuid IS NULL OR a.org_id = sqlc.narg('org_id')::uuid)
    AND (NOT sqlc.arg('installation_only')::bool OR a.org_id IS NULL)
    AND (cardinality(sqlc.arg('actions')::text[]) = 0 OR a.action = ANY(sqlc.arg('actions')::text[]))
    AND (sqlc.narg('workspace_id')::uuid IS NULL OR a.workspace_id = sqlc.narg('workspace_id')::uuid OR a.workspace_id IS NULL)
    AND (sqlc.narg('resource_id')::uuid IS NULL OR a.resource_id = sqlc.narg('resource_id')::uuid)
    AND (sqlc.narg('environment_id')::uuid IS NULL OR a.environment_id = sqlc.narg('environment_id')::uuid)
    AND (sqlc.narg('actor_id')::uuid IS NULL OR a.principal_id = sqlc.narg('actor_id')::uuid)
    AND (sqlc.narg('actor_type')::text IS NULL OR a.principal_type::text = sqlc.narg('actor_type')::text)
    AND (sqlc.narg('start_time')::timestamptz IS NULL OR a.occurred_at >= sqlc.narg('start_time')::timestamptz)
    AND (sqlc.narg('end_time')::timestamptz IS NULL OR a.occurred_at < sqlc.narg('end_time')::timestamptz)
    AND (sqlc.narg('after_position')::bigint IS NULL OR a.stream_position > sqlc.narg('after_position')::bigint)
    LIMIT sqlc.arg('row_limit')
) capped;

-- name: CountAuditFacets :many
-- Counts each facet key's values over the newest row_limit records the filters select.
SELECT f.key::text AS key, f.value::text AS value, count(*) AS records
FROM (
    SELECT a.action, a.outcome, a.principal_type, a.principal_name, r.name AS resource_name
    FROM audit_log a
    LEFT JOIN resources r ON r.id = a.resource_id
    WHERE (sqlc.narg('org_id')::uuid IS NULL OR a.org_id = sqlc.narg('org_id')::uuid)
    AND (NOT sqlc.arg('installation_only')::bool OR a.org_id IS NULL)
    AND (cardinality(sqlc.arg('actions')::text[]) = 0 OR a.action = ANY(sqlc.arg('actions')::text[]))
    AND (sqlc.narg('workspace_id')::uuid IS NULL OR a.workspace_id = sqlc.narg('workspace_id')::uuid OR a.workspace_id IS NULL)
    AND (sqlc.narg('resource_id')::uuid IS NULL OR a.resource_id = sqlc.narg('resource_id')::uuid)
    AND (sqlc.narg('environment_id')::uuid IS NULL OR a.environment_id = sqlc.narg('environment_id')::uuid)
    AND (sqlc.narg('actor_id')::uuid IS NULL OR a.principal_id = sqlc.narg('actor_id')::uuid)
    AND (sqlc.narg('actor_type')::text IS NULL OR a.principal_type::text = sqlc.narg('actor_type')::text)
    AND (sqlc.narg('start_time')::timestamptz IS NULL OR a.occurred_at >= sqlc.narg('start_time')::timestamptz)
    AND (sqlc.narg('end_time')::timestamptz IS NULL OR a.occurred_at < sqlc.narg('end_time')::timestamptz)
    AND (sqlc.narg('after_position')::bigint IS NULL OR a.stream_position > sqlc.narg('after_position')::bigint)
    ORDER BY a.seq DESC
    LIMIT sqlc.arg('row_limit')
) a
CROSS JOIN LATERAL (VALUES
    ('type', a.action),
    ('outcome', a.outcome::text),
    ('actor', CASE WHEN a.principal_type = 'system' THEN 'system' ELSE a.principal_name END),
    ('resource', COALESCE(a.resource_name, ''))
) f(key, value)
WHERE f.value <> ''
GROUP BY f.key, f.value
ORDER BY f.key, count(*) DESC, f.value;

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
