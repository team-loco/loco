-- +goose Up
-- The shell line a Railpack image runs by default: empty when Railpack detected none, NULL for a
-- Dockerfile build and for a build that has not recorded one.
ALTER TABLE builds ADD COLUMN start_command TEXT;

-- +goose Down
ALTER TABLE builds DROP COLUMN IF EXISTS start_command;
