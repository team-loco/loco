-- +goose Up
-- Reported by the agent for a storage class whose volumes take space as files are written, NULL for any other:
-- the pool on each server, and the sizes of Loco's volumes that have a disk.
ALTER TABLE cluster_heartbeats
    ADD COLUMN volume_pools JSONB,
    ADD COLUMN volume_placed_bytes BIGINT;

-- What a volume takes from its cluster's storage: the size it has or waits for, or the disk of a deleted one until
-- the cluster confirms the deletion. NULL for a lost disk, which is never made again, and for anything but a volume.
ALTER TABLE placements ADD COLUMN volume_promised_bytes BIGINT GENERATED ALWAYS AS (
    CASE WHEN desired_deleted THEN volume_size_gib * 1073741824::bigint
         WHEN volume_had_disk AND volume_size_gib IS NULL THEN NULL
         WHEN desired_spec->'app_spec' ? 'volumeSpec' THEN memory_bytes(desired_spec #>> '{app_spec,volumeSpec,size}')
    END) STORED;

CREATE INDEX idx_placements_volume_promises ON placements (cluster_id) INCLUDE (volume_promised_bytes)
    WHERE volume_promised_bytes IS NOT NULL;

-- +goose Down
ALTER TABLE placements DROP COLUMN volume_promised_bytes;

ALTER TABLE cluster_heartbeats
    DROP COLUMN volume_placed_bytes,
    DROP COLUMN volume_pools;
