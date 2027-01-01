-- +goose Up
-- The deployments that mount a volume, newest first.
CREATE INDEX idx_deployment_requests_volume ON deployment_requests (
    (spec -> 'volume' ->> 'volumeId'), environment_id, created_at DESC, id DESC
)
WHERE
    spec ? 'volume';

-- +goose Down
DROP INDEX idx_deployment_requests_volume;
