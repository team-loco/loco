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
WITH expired AS MATERIALIZED (
    SELECT e.seq FROM events e
    WHERE e.recorded_at < sqlc.arg('cutoff') AND e.stream_position IS NOT NULL
    ORDER BY e.seq LIMIT sqlc.arg('batch_size') FOR UPDATE
)
DELETE FROM events WHERE seq IN (SELECT seq FROM expired);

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
), locked_events AS MATERIALIZED (
    SELECT e.seq FROM events e JOIN batch USING(seq) ORDER BY e.seq FOR NO KEY UPDATE OF e
), published_events AS (
    UPDATE events SET stream_position = batch.position FROM batch JOIN locked_events USING(seq) WHERE events.seq = batch.seq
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
