-- name: InsertEvent :one
INSERT INTO events (type, org_id, workspace_id, resource_id, environment_id, deployment_id, actor_type, actor_id, subject_type, subject_id, request_id, traceparent, data,
                    actor_token_name, actor_token_type, acted_as_operator)
SELECT $1, $2, $3, $4, $12, $13, $5, $6, $7, $8, $9, $10, $11, t.name, t.entity_type::text, sqlc.arg('acted_as_operator')::boolean
FROM (SELECT 1) one
LEFT JOIN api_tokens t ON $5 = 'api_token' AND t.id = $6
RETURNING seq;

-- name: DeleteEventsBefore :execrows
DELETE FROM events
WHERE seq IN (
    SELECT e.seq FROM events e
    WHERE e.created_at < sqlc.arg('cutoff') AND e.stream_position IS NOT NULL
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
