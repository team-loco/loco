-- +goose Up
-- The size a volume's disk has or is growing to, as its cluster last reported it. NULL while none is reported.
ALTER TABLE placements ADD COLUMN volume_size_gib INTEGER;

-- +goose Down
ALTER TABLE placements DROP COLUMN volume_size_gib;
