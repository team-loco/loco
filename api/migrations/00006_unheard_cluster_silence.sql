-- +goose Up
-- A cluster whose agent joined and has sent no heartbeat has a row holding only silent_since, the time it joined.
ALTER TABLE cluster_heartbeats
    ALTER COLUMN last_heartbeat DROP NOT NULL,
    ALTER COLUMN health_status DROP NOT NULL,
    ADD CONSTRAINT cluster_heartbeats_heard_or_silent CHECK (
        (last_heartbeat IS NOT NULL AND health_status IS NOT NULL) OR silent_since IS NOT NULL
    );

-- +goose Down
DELETE FROM cluster_heartbeats WHERE last_heartbeat IS NULL;
ALTER TABLE cluster_heartbeats
    DROP CONSTRAINT cluster_heartbeats_heard_or_silent,
    ALTER COLUMN last_heartbeat SET NOT NULL,
    ALTER COLUMN health_status SET NOT NULL;
