-- +goose Up
-- Reported by the agent for a storage class whose volumes take space as files are written, NULL for any other:
-- the pool on each server, and the sizes of Loco's volumes that have a disk.
ALTER TABLE cluster_heartbeats
    ADD COLUMN volume_pools JSONB,
    ADD COLUMN volume_placed_bytes BIGINT;

-- +goose Down
ALTER TABLE cluster_heartbeats
    DROP COLUMN volume_placed_bytes,
    DROP COLUMN volume_pools;
