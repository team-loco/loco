-- +goose Up
ALTER TYPE resource_type ADD VALUE IF NOT EXISTS 'volume';

-- Which service or job each volume is attached to, per environment: one user per volume and one
-- volume per user.
CREATE TABLE volume_mounts (
    resource_id UUID NOT NULL,
    environment_id UUID NOT NULL,
    volume_id UUID NOT NULL,
    PRIMARY KEY (resource_id, environment_id),
    CONSTRAINT uniq_volume_mounts_volume UNIQUE (volume_id, environment_id),
    CHECK (volume_id <> resource_id),
    FOREIGN KEY (resource_id, environment_id) REFERENCES resource_environments (resource_id, environment_id) ON DELETE CASCADE,
    -- Checked at commit: deleting an environment removes the volume and its user in either order.
    CONSTRAINT volume_mounts_volume_in_use FOREIGN KEY (volume_id, environment_id) REFERENCES resource_environments (resource_id, environment_id) DEFERRABLE INITIALLY DEFERRED
);

-- When Loco deletes the disk of a volume someone deleted; NULL for every other resource.
ALTER TABLE resource_environments ADD COLUMN volume_delete_after TIMESTAMPTZ;

CREATE INDEX idx_resource_environments_volume_delete_after ON resource_environments (volume_delete_after)
WHERE
    volume_delete_after IS NOT NULL;

ALTER TABLE org_limit_overrides ADD COLUMN volume_storage_gib INT CHECK (volume_storage_gib > 0);

-- Reported by the agent: whether the cluster has storage for volumes, and the largest volume that
-- fits on one of its nodes, or NULL when the agent does not know.
ALTER TABLE clusters
    ADD COLUMN volumes BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN volume_largest_free_bytes BIGINT;

CREATE OR REPLACE VIEW deployment_regions AS
SELECT d.id AS deployment_id, i.cluster_id, i.region,
       CASE WHEN resource.type = 'service' THEN (d.spec->'regions'->i.region->>'minReplicas')::int ELSE 1 END::int AS desired_replicas,
       i.status::placement_status AS status,
       i.deployed, i.placed_at, i.started_at, i.completed_at, i.replacement AS superseded_by,
       concat_ws('@', concat_ws(':', d.image_repository, NULLIF(d.image_tag,'')), NULLIF(d.image_digest,''))::text AS image,
       i.revision, i.snapshot
FROM deployment_requests d
JOIN resources resource ON resource.id = d.resource_id
CROSS JOIN LATERAL (
    SELECT DISTINCT ON (region) * FROM (
        SELECT r.cluster_id, r.region, r.outcome AS status, r.deployed,
               r.placed_at, r.started_at, r.completed_at,
               COALESCE(report.observed_revision,r.revision) AS revision,
               COALESCE(report.rollout,r.snapshot) AS snapshot, r.superseded_by AS replacement, 0 AS priority
        FROM deployment_region_results r
        LEFT JOIN placements report ON report.reported_deployment_id = r.deployment_id
          AND report.cluster_id = r.cluster_id AND report.region = r.region
          AND r.outcome IN ('deploying','running','degraded','canceled')
        WHERE r.deployment_id = d.id
        UNION ALL
        SELECT p.cluster_id, p.region, p.status, p.deployed,
               p.placed_at, p.started_at, p.completed_at, p.desired_revision,
               CASE WHEN p.reported_deployment_id = p.deployment_id THEN p.rollout ELSE '{}'::jsonb END, NULL::uuid, 1
        FROM placements p WHERE p.deployment_id = d.id AND NOT p.desired_deleted
        UNION ALL
        SELECT p.cluster_id, p.region, 'pending'::placement_status, false,
               NULL::timestamptz, NULL::timestamptz, NULL::timestamptz, 0::bigint, '{}'::jsonb, NULL::uuid, 2
        FROM placements p WHERE p.pending_deployment_id = d.id
    ) inputs
    ORDER BY region, priority DESC
) i;

CREATE OR REPLACE VIEW live_regions AS
SELECT d.id AS deployment_id, p.resource_id, p.environment_id, p.cluster_id, p.region,
       CASE WHEN r.type = 'service' THEN (d.spec->'regions'->p.region->>'minReplicas')::int ELSE 1 END::int AS desired_replicas,
       CASE WHEN p.pending_deployment_id IS NOT NULL THEN 'pending'::placement_status ELSE p.status END::placement_status AS status
FROM placements p
JOIN deployment_requests d ON d.id = COALESCE(p.pending_deployment_id,p.deployment_id)
JOIN resources r ON r.id = p.resource_id
WHERE p.pending_deployment_id IS NOT NULL OR NOT p.desired_deleted;

-- +goose Down
CREATE OR REPLACE VIEW live_regions AS
SELECT d.id AS deployment_id, p.resource_id, p.environment_id, p.cluster_id, p.region,
       CASE WHEN r.type IN ('job', 'bucket') THEN 1 ELSE (d.spec->'regions'->p.region->>'minReplicas')::int END::int AS desired_replicas,
       CASE WHEN p.pending_deployment_id IS NOT NULL THEN 'pending'::placement_status ELSE p.status END::placement_status AS status
FROM placements p
JOIN deployment_requests d ON d.id = COALESCE(p.pending_deployment_id,p.deployment_id)
JOIN resources r ON r.id = p.resource_id
WHERE p.pending_deployment_id IS NOT NULL OR NOT p.desired_deleted;

CREATE OR REPLACE VIEW deployment_regions AS
SELECT d.id AS deployment_id, i.cluster_id, i.region,
       CASE WHEN resource.type IN ('job', 'bucket') THEN 1 ELSE (d.spec->'regions'->i.region->>'minReplicas')::int END::int AS desired_replicas,
       i.status::placement_status AS status,
       i.deployed, i.placed_at, i.started_at, i.completed_at, i.replacement AS superseded_by,
       concat_ws('@', concat_ws(':', d.image_repository, NULLIF(d.image_tag,'')), NULLIF(d.image_digest,''))::text AS image,
       i.revision, i.snapshot
FROM deployment_requests d
JOIN resources resource ON resource.id = d.resource_id
CROSS JOIN LATERAL (
    SELECT DISTINCT ON (region) * FROM (
        SELECT r.cluster_id, r.region, r.outcome AS status, r.deployed,
               r.placed_at, r.started_at, r.completed_at,
               COALESCE(report.observed_revision,r.revision) AS revision,
               COALESCE(report.rollout,r.snapshot) AS snapshot, r.superseded_by AS replacement, 0 AS priority
        FROM deployment_region_results r
        LEFT JOIN placements report ON report.reported_deployment_id = r.deployment_id
          AND report.cluster_id = r.cluster_id AND report.region = r.region
          AND r.outcome IN ('deploying','running','degraded','canceled')
        WHERE r.deployment_id = d.id
        UNION ALL
        SELECT p.cluster_id, p.region, p.status, p.deployed,
               p.placed_at, p.started_at, p.completed_at, p.desired_revision,
               CASE WHEN p.reported_deployment_id = p.deployment_id THEN p.rollout ELSE '{}'::jsonb END, NULL::uuid, 1
        FROM placements p WHERE p.deployment_id = d.id AND NOT p.desired_deleted
        UNION ALL
        SELECT p.cluster_id, p.region, 'pending'::placement_status, false,
               NULL::timestamptz, NULL::timestamptz, NULL::timestamptz, 0::bigint, '{}'::jsonb, NULL::uuid, 2
        FROM placements p WHERE p.pending_deployment_id = d.id
    ) inputs
    ORDER BY region, priority DESC
) i;

ALTER TABLE clusters
    DROP COLUMN volume_largest_free_bytes,
    DROP COLUMN volumes;

ALTER TABLE org_limit_overrides DROP COLUMN volume_storage_gib;

ALTER TABLE resource_environments DROP COLUMN volume_delete_after;

DROP TABLE volume_mounts;
