-- +goose Up
-- When someone asked for the backup of a volume that its cluster has yet to make or fail, NULL without one.
ALTER TABLE placements ADD COLUMN volume_backup_requested_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE placements DROP COLUMN volume_backup_requested_at;
