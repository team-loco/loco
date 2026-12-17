-- name: CreateWebhook :one
INSERT INTO webhooks (id, kind, workspace_id, name, url, provider, kek_id, wrapped_dek, secret, event_types, created_by)
VALUES (
    sqlc.arg('id'), sqlc.arg('kind')::webhook_kind, sqlc.narg('workspace_id')::uuid, sqlc.arg('name'), sqlc.arg('url'),
    sqlc.arg('provider'), sqlc.arg('kek_id'), sqlc.arg('wrapped_dek'), sqlc.arg('secret'),
    sqlc.arg('event_types'), sqlc.narg('created_by')
)
RETURNING *;

-- name: ListWorkspaceWebhooks :many
SELECT * FROM webhooks
WHERE kind = 'workspace' AND workspace_id = sqlc.arg('workspace_id')::uuid
ORDER BY created_at;

-- name: ListInstallWebhooks :many
SELECT * FROM webhooks WHERE kind = 'install' ORDER BY created_at;

-- name: CountWorkspaceWebhooks :one
SELECT count(*) FROM webhooks WHERE kind = 'workspace' AND workspace_id = sqlc.arg('workspace_id')::uuid;

-- name: LockWebhook :one
SELECT * FROM webhooks
WHERE id = sqlc.arg('id') AND kind = sqlc.arg('kind')::webhook_kind AND workspace_id IS NOT DISTINCT FROM sqlc.narg('workspace_id')::uuid
FOR UPDATE;

-- name: GetWebhook :one
SELECT * FROM webhooks
WHERE id = sqlc.arg('id') AND kind = sqlc.arg('kind')::webhook_kind AND workspace_id IS NOT DISTINCT FROM sqlc.narg('workspace_id')::uuid;

-- name: UpdateWebhook :one
UPDATE webhooks
SET name = sqlc.arg('name'), url = sqlc.arg('url'), event_types = sqlc.arg('event_types')
WHERE id = sqlc.arg('id') AND kind = sqlc.arg('kind')::webhook_kind AND workspace_id IS NOT DISTINCT FROM sqlc.narg('workspace_id')::uuid
RETURNING *;

-- name: RotateWebhookSecret :one
UPDATE webhooks
SET previous_secret = CASE WHEN sqlc.arg('grace_seconds')::int > 0 THEN secret END,
    previous_secret_expires_at = CASE
        WHEN sqlc.arg('grace_seconds')::int > 0 THEN NOW() + make_interval(secs => sqlc.arg('grace_seconds')::int)
    END,
    secret = sqlc.arg('secret')
WHERE id = sqlc.arg('id') AND kind = sqlc.arg('kind')::webhook_kind AND workspace_id IS NOT DISTINCT FROM sqlc.narg('workspace_id')::uuid
RETURNING *;

-- name: DeleteWebhook :execrows
DELETE FROM webhooks
WHERE id = sqlc.arg('id') AND kind = sqlc.arg('kind')::webhook_kind AND workspace_id IS NOT DISTINCT FROM sqlc.narg('workspace_id')::uuid;

-- name: ListWebhookDeliveries :many
SELECT d.id, d.status, d.attempts, d.next_attempt_at, d.last_error, d.last_status_code, d.created_at, d.delivered_at,
       d.record_type AS event_type, d.record_id AS event_id
FROM webhook_delivery_results d
WHERE d.webhook_id = sqlc.arg('webhook_id')
  AND (sqlc.arg('status')::text = '' OR d.status = sqlc.arg('status'))
  AND (NOT sqlc.arg('failing')::boolean OR d.failing)
  AND (sqlc.narg('page_token')::text IS NULL
       OR (d.created_at, d.id) < (
         sqlc.narg('page_created_at')::timestamptz,
         sqlc.narg('page_token')::uuid
       ))
ORDER BY d.created_at DESC, d.id DESC
LIMIT sqlc.arg('max_rows');

-- name: CountWebhookDeliveries :one
SELECT
  (SELECT COUNT(*) FROM (
     SELECT 1 FROM webhook_delivery_results ra WHERE ra.webhook_id = sqlc.arg('webhook_id')
     LIMIT sqlc.arg('max_rows')) a)::bigint AS all_count,
  (SELECT COUNT(*) FROM (
     SELECT 1 FROM webhook_delivery_results rf WHERE rf.webhook_id = sqlc.arg('webhook_id') AND rf.failing
     LIMIT sqlc.arg('max_rows')) f)::bigint AS failing_count,
  (SELECT COUNT(*) FROM (
     SELECT 1 FROM webhook_delivery_results rm
     WHERE rm.webhook_id = sqlc.arg('webhook_id')
       AND (sqlc.arg('status')::text = '' OR rm.status = sqlc.arg('status'))
       AND (NOT sqlc.arg('failing')::boolean OR rm.failing)
     LIMIT sqlc.arg('max_rows')) m)::bigint AS total_count;

-- name: LockWebhookDeliveryStatus :one
SELECT status FROM webhook_deliveries
WHERE id = sqlc.arg('id') AND webhook_id = sqlc.arg('webhook_id')
FOR UPDATE;

-- name: RequeueWebhookDelivery :exec
UPDATE webhook_deliveries
SET status = 'pending', attempts = 0, next_attempt_at = NOW(), delivered_at = NULL, last_error = NULL, last_status_code = 0
WHERE id = $1;

-- name: GetWebhookDeliveryPayload :one
-- The delivery's event with its producer and, for a build or deployment, the principal that requested
-- it; or its audit record with the principal, the target as subject and its changes. Principals carry
-- the name and email the audit record holds. Severity, region and the resource's and environment's
-- current names are what Slack and Discord messages show.
SELECT d.id, d.status, w.id AS webhook_id, w.url, w.provider, w.kek_id, w.wrapped_dek,
       w.secret, w.previous_secret, w.previous_secret_expires_at, w.kind,
       'event'::text AS record, e.seq, e.id AS event_id, e.type, e.org_id, e.workspace_id, e.resource_id,
       e.environment_id, e.producer_type::text AS source_type, e.producer_id AS source_id,
       e.subject_type, e.subject_id, e.reason, e.message, e.request_id, e.traceparent, e.data, '{}'::jsonb AS changes,
       e.recorded_at, ''::text AS source_name, ''::text AS source_email,
       COALESCE(ia.principal_type::text, '')::text AS initiator_type, ia.principal_id AS initiator_id,
       COALESCE(ia.principal_name, '')::text AS initiator_name, COALESCE(ia.principal_email, '')::text AS initiator_email,
       event_severity(e.type, e.data)::text AS severity, event_region(e.data)::text AS region,
       COALESCE(r.name, '')::text AS resource_name, COALESCE(en.name, '')::text AS environment_name
FROM webhook_deliveries d
JOIN webhooks w ON w.id = d.webhook_id
JOIN events e ON e.seq = d.event_seq
LEFT JOIN resources r ON r.id = e.resource_id
LEFT JOIN environments en ON en.id = e.environment_id
LEFT JOIN builds sb ON e.subject_type = 'build' AND sb.id = e.subject_id
LEFT JOIN deployments sd ON e.subject_type = 'deployment' AND sd.id = e.subject_id
LEFT JOIN audit_log ia ON ia.id = COALESCE(sb.requested_by_audit_id, sd.requested_by_audit_id)
WHERE d.id = $1
UNION ALL
SELECT d.id, d.status, w.id, w.url, w.provider, w.kek_id, w.wrapped_dek,
       w.secret, w.previous_secret, w.previous_secret_expires_at, w.kind,
       'audit', a.seq, a.id, a.action, a.org_id, a.workspace_id, a.resource_id, a.environment_id,
       a.principal_type::text, a.principal_id, a.target_type, a.target_id, '', '', a.request_id, a.traceparent,
       a.data, a.changes, a.occurred_at, a.principal_name, a.principal_email, ''::text, NULL::uuid, ''::text, ''::text,
       'normal', event_region(a.data), COALESCE(r.name, ''), COALESCE(en.name, '')
FROM webhook_deliveries d
JOIN webhooks w ON w.id = d.webhook_id
JOIN audit_log a ON a.seq = d.audit_seq
LEFT JOIN resources r ON r.id = a.resource_id
LEFT JOIN environments en ON en.id = a.environment_id
WHERE d.id = $1;

-- name: FinishWebhookDelivery :execrows
UPDATE webhook_deliveries
SET status = sqlc.arg('status'),
    last_error = sqlc.narg('last_error'),
    last_status_code = sqlc.arg('last_status_code'),
    next_attempt_at = sqlc.arg('next_attempt_at'),
    delivered_at = sqlc.narg('delivered_at'),
    attempts = sqlc.arg('attempts')
WHERE id = sqlc.arg('id') AND status = 'pending';

-- name: PostponeWebhookDelivery :exec
UPDATE webhook_deliveries
SET last_error = sqlc.arg('last_error'),
    last_status_code = 0,
    next_attempt_at = sqlc.arg('next_attempt_at')
WHERE id = sqlc.arg('id');

-- name: DeleteWebhookDeliveriesBefore :execrows
DELETE FROM webhook_deliveries
WHERE id IN (
    SELECT d.id FROM webhook_deliveries d
    WHERE d.created_at < sqlc.arg('cutoff')
    LIMIT sqlc.arg('batch_size')
);
