-- +goose Up
-- Whether the cluster ever reported a disk for the volume. A report never clears it.
ALTER TABLE placements ADD COLUMN volume_had_disk BOOLEAN NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE placements DROP COLUMN volume_had_disk;
