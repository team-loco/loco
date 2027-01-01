-- +goose Up
-- Separate from 00010_volumes.sql: a new enum value cannot be used in the transaction that adds it.
CREATE INDEX idx_resources_volumes ON resources (workspace_id) WHERE type = 'volume';

-- +goose Down
DROP INDEX idx_resources_volumes;
