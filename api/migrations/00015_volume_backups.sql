-- +goose Up
-- The copies of a volume as its region last reported them. They outlive the region.
CREATE TABLE volume_backups (
    resource_id UUID NOT NULL,
    environment_id UUID NOT NULL,
    -- loco.deployment.v1.VolumeBackups as JSON.
    report JSONB NOT NULL,
    reported_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (resource_id, environment_id),
    FOREIGN KEY (resource_id, environment_id)
        REFERENCES resource_environments (resource_id, environment_id) ON DELETE CASCADE
);

-- Reported by the agent: whether the cluster copies its volumes every day.
ALTER TABLE clusters ADD COLUMN volume_backups BOOLEAN NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE clusters DROP COLUMN volume_backups;
DROP TABLE volume_backups;
