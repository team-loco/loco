-- +goose Up
-- An environment's builds, newest first.
CREATE INDEX builds_origin_environment_created_idx ON builds (origin_environment_id, created_at DESC, id DESC);

-- +goose Down
DROP INDEX IF EXISTS builds_origin_environment_created_idx;
