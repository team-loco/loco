-- name: InsertEvent :one
INSERT INTO events (
    type, org_id, workspace_id, resource_id, environment_id, deployment_id, producer_type, producer_id,
    subject_type, subject_id, reason, message, request_id, traceparent, data, occurred_at
) VALUES (
    sqlc.arg('type'), sqlc.narg('org_id'), sqlc.narg('workspace_id'), sqlc.narg('resource_id'),
    sqlc.narg('environment_id'), sqlc.narg('deployment_id'), sqlc.arg('producer_type'), sqlc.narg('producer_id'),
    sqlc.narg('subject_type'), sqlc.narg('subject_id'), sqlc.arg('reason'), sqlc.arg('message'),
    sqlc.narg('request_id'), sqlc.narg('traceparent'), sqlc.arg('data'),
    COALESCE(sqlc.narg('occurred_at')::timestamptz, NOW())
)
RETURNING seq;

-- name: DeleteEventsBefore :execrows
DELETE FROM events
WHERE seq IN (
    SELECT e.seq FROM events e
    WHERE e.recorded_at < sqlc.arg('cutoff') AND e.stream_position IS NOT NULL
    LIMIT sqlc.arg('batch_size')
);

-- name: GetEventStreamPosition :one
SELECT position FROM event_stream_counter WHERE singleton;

-- name: LockEventStreamCounter :one
SELECT position FROM event_stream_counter WHERE singleton FOR UPDATE;

-- name: PublishEvents :one
-- Numbers the unpublished events and audit records together, in seq order.
WITH unpublished AS (
    SELECT u.seq FROM (
        (SELECT seq FROM events WHERE stream_position IS NULL ORDER BY seq LIMIT sqlc.arg('batch_size'))
        UNION ALL
        (SELECT seq FROM audit_log WHERE stream_position IS NULL ORDER BY seq LIMIT sqlc.arg('batch_size'))
    ) u
    ORDER BY u.seq
    LIMIT sqlc.arg('batch_size')
), batch AS (
    SELECT seq, sqlc.arg('position')::bigint + row_number() OVER (ORDER BY seq) AS position FROM unpublished
), published_events AS (
    UPDATE events SET stream_position = batch.position FROM batch WHERE events.seq = batch.seq
    RETURNING events.stream_position
), published_audit AS (
    UPDATE audit_log SET stream_position = batch.position FROM batch WHERE audit_log.seq = batch.seq
    RETURNING audit_log.stream_position
)
UPDATE event_stream_counter
SET position = COALESCE((
    SELECT max(p.stream_position) FROM (
        SELECT stream_position FROM published_events UNION ALL SELECT stream_position FROM published_audit
    ) p
), position)
WHERE singleton
RETURNING position;

-- name: NotifyPublishedRecords :exec
-- Notifies the routing keys of the records published after after_position: the nil UUID, and each record's
-- organization, workspace and resource. The payload names scopes only; streams read the records themselves.
SELECT pg_notify(k.channel, k.key::text) FROM (
    SELECT sqlc.arg('events_channel')::text AS channel,
        unnest(ARRAY[e.org_id, e.workspace_id, e.resource_id, '00000000-0000-0000-0000-000000000000'::uuid]) AS key
    FROM events e WHERE e.stream_position > sqlc.arg('after_position')::bigint
    UNION
    SELECT sqlc.arg('audit_channel')::text,
        unnest(ARRAY[a.org_id, a.workspace_id, a.resource_id, '00000000-0000-0000-0000-000000000000'::uuid])
    FROM audit_log a WHERE a.stream_position > sqlc.arg('after_position')::bigint
) k
WHERE k.key IS NOT NULL;

-- name: ListEvents :many
-- The events events_matching selects, newest first.
SELECT e.*, event_severity(e.type, e.data) AS severity, event_region(e.data) AS region, COALESCE(o.name, '')::text AS org_name, ip.principal AS initiator,
    COALESCE(r.name, '')::text AS resource_name, COALESCE(r.slug, '')::text AS resource_slug
FROM events_matching(
    sqlc.narg('org_id')::uuid, sqlc.arg('installation_only')::bool, sqlc.arg('types')::text[],
    sqlc.narg('workspace_id')::uuid, sqlc.narg('resource_id')::uuid, sqlc.narg('resource_ids')::uuid[],
    sqlc.arg('resources_only')::bool, sqlc.narg('environment_id')::uuid, sqlc.narg('deployment_id')::uuid,
    sqlc.narg('start_time')::timestamptz, sqlc.narg('end_time')::timestamptz,
    sqlc.narg('after_position')::bigint, sqlc.narg('before_seq')::bigint, sqlc.arg('filter_types')::text[],
    sqlc.arg('severities')::text[], sqlc.arg('regions')::text[], sqlc.arg('reasons')::text[],
    sqlc.arg('producers')::text[], sqlc.arg('resources')::text[],
    sqlc.narg('request_id')::text) e
LEFT JOIN organizations o ON o.id = e.org_id
LEFT JOIN resources r ON r.id = e.resource_id
LEFT JOIN builds sb ON e.subject_type = 'build' AND sb.id = e.subject_id
LEFT JOIN deployments sd ON e.subject_type = 'deployment' AND sd.id = e.subject_id
LEFT JOIN audit_principals ip ON ip.id = COALESCE(sb.requested_by_audit_id, sd.requested_by_audit_id)
WHERE sqlc.narg('seqs')::bigint[] IS NULL OR e.seq = ANY(sqlc.narg('seqs')::bigint[])
ORDER BY e.seq DESC
LIMIT sqlc.arg('row_limit');

-- name: StreamEvents :many
-- The events events_matching selects, in stream order.
SELECT e.*, event_severity(e.type, e.data) AS severity, event_region(e.data) AS region, COALESCE(o.name, '')::text AS org_name, ip.principal AS initiator,
    COALESCE(r.name, '')::text AS resource_name, COALESCE(r.slug, '')::text AS resource_slug
FROM events_matching(
    sqlc.narg('org_id')::uuid, sqlc.arg('installation_only')::bool, sqlc.arg('types')::text[],
    sqlc.narg('workspace_id')::uuid, sqlc.narg('resource_id')::uuid, sqlc.narg('resource_ids')::uuid[],
    sqlc.arg('resources_only')::bool, sqlc.narg('environment_id')::uuid, sqlc.narg('deployment_id')::uuid,
    sqlc.narg('start_time')::timestamptz, sqlc.narg('end_time')::timestamptz,
    sqlc.narg('after_position')::bigint, sqlc.narg('before_seq')::bigint, sqlc.arg('filter_types')::text[],
    sqlc.arg('severities')::text[], sqlc.arg('regions')::text[], sqlc.arg('reasons')::text[],
    sqlc.arg('producers')::text[], sqlc.arg('resources')::text[],
    sqlc.narg('request_id')::text) e
LEFT JOIN organizations o ON o.id = e.org_id
LEFT JOIN resources r ON r.id = e.resource_id
LEFT JOIN builds sb ON e.subject_type = 'build' AND sb.id = e.subject_id
LEFT JOIN deployments sd ON e.subject_type = 'deployment' AND sd.id = e.subject_id
LEFT JOIN audit_principals ip ON ip.id = COALESCE(sb.requested_by_audit_id, sd.requested_by_audit_id)
WHERE sqlc.narg('seqs')::bigint[] IS NULL OR e.seq = ANY(sqlc.narg('seqs')::bigint[])
ORDER BY e.stream_position
LIMIT sqlc.arg('row_limit');

-- name: CountEvents :one
-- Counts the events events_matching selects, at most row_limit of them.
SELECT count(*) FROM (
    SELECT 1 FROM events_matching(
    sqlc.narg('org_id')::uuid, sqlc.arg('installation_only')::bool, sqlc.arg('types')::text[],
    sqlc.narg('workspace_id')::uuid, sqlc.narg('resource_id')::uuid, sqlc.narg('resource_ids')::uuid[],
    sqlc.arg('resources_only')::bool, sqlc.narg('environment_id')::uuid, sqlc.narg('deployment_id')::uuid,
    sqlc.narg('start_time')::timestamptz, sqlc.narg('end_time')::timestamptz,
    sqlc.narg('after_position')::bigint, sqlc.narg('before_seq')::bigint, sqlc.arg('filter_types')::text[],
    sqlc.arg('severities')::text[], sqlc.arg('regions')::text[], sqlc.arg('reasons')::text[],
    sqlc.arg('producers')::text[], sqlc.arg('resources')::text[],
    sqlc.narg('request_id')::text) e
    WHERE sqlc.narg('seqs')::bigint[] IS NULL OR e.seq = ANY(sqlc.narg('seqs')::bigint[])
    LIMIT sqlc.arg('row_limit')
) capped;

-- name: CountEventFacets :many
-- The events per value of each facet key, over the newest row_limit events the scope selects.
SELECT f.key::text AS key, f.value::text AS value, count(*) AS events
FROM (
    SELECT e.type, e.data, e.reason, e.producer_type, rn.name AS resource_name
    FROM events_matching(
    sqlc.narg('org_id')::uuid, sqlc.arg('installation_only')::bool, sqlc.arg('types')::text[],
    sqlc.narg('workspace_id')::uuid, sqlc.narg('resource_id')::uuid, sqlc.narg('resource_ids')::uuid[],
    sqlc.arg('resources_only')::bool, sqlc.narg('environment_id')::uuid, sqlc.narg('deployment_id')::uuid,
    sqlc.narg('start_time')::timestamptz, sqlc.narg('end_time')::timestamptz,
    sqlc.narg('after_position')::bigint, sqlc.narg('before_seq')::bigint, '{}', '{}', '{}', '{}', '{}', '{}', NULL) e
    LEFT JOIN resources rn ON rn.id = e.resource_id
    ORDER BY e.seq DESC
    LIMIT sqlc.arg('row_limit')
) e
CROSS JOIN LATERAL (VALUES
    ('type'::text, e.type), ('severity', event_severity(e.type, e.data)), ('region', event_region(e.data)),
    ('reason', e.reason), ('producer', e.producer_type::text), ('resource', COALESCE(e.resource_name, ''))
) f(key, value)
WHERE f.value <> ''
GROUP BY f.key, f.value
ORDER BY f.key, count(*) DESC, f.value;
