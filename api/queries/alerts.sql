-- name: ListAlerts :many
SELECT * FROM alerts ORDER BY fingerprint;

-- name: ObserveAlert :one
-- Records that an alert's condition holds: a new alert starts pending at now; a known one takes the new value.
INSERT INTO alerts (fingerprint, labels, value, summary, active_at)
VALUES (sqlc.arg(fingerprint), sqlc.arg(labels), sqlc.arg(value), sqlc.arg(summary), sqlc.arg(now))
ON CONFLICT (fingerprint) DO UPDATE SET value = EXCLUDED.value, summary = EXCLUDED.summary, absent_since = NULL
RETURNING *;

-- name: FireAlert :exec
UPDATE alerts SET fired_at = sqlc.arg(now) WHERE fingerprint = sqlc.arg(fingerprint);

-- name: MarkAlertAbsent :exec
UPDATE alerts SET absent_since = sqlc.arg(now) WHERE fingerprint = sqlc.arg(fingerprint);

-- name: DeleteAlert :exec
DELETE FROM alerts WHERE fingerprint = $1;
