-- +goose Up
-- The line a Railpack image runs by default: empty when none was detected, NULL when none is recorded.
ALTER TABLE builds ADD COLUMN start_command TEXT;

-- +goose Down
ALTER TABLE builds DROP COLUMN IF EXISTS start_command;
