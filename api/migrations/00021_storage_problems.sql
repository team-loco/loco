-- +goose Up
-- When the cluster first reported a disk for the volume; NULL while it never has. A report never clears it.
ALTER TABLE placements ADD COLUMN volume_disk_since TIMESTAMPTZ;

UPDATE placements SET volume_disk_since = COALESCE(started_at, created_at) WHERE volume_had_disk;

ALTER TABLE placements ALTER COLUMN volume_promised_bytes SET EXPRESSION AS (
    CASE WHEN desired_deleted THEN volume_size_gib * 1073741824::bigint
         WHEN volume_disk_since IS NOT NULL AND volume_size_gib IS NULL THEN NULL
         WHEN desired_spec->'app_spec' ? 'volumeSpec' THEN memory_bytes(desired_spec #>> '{app_spec,volumeSpec,size}')
    END);

ALTER TABLE placements DROP COLUMN volume_had_disk;

-- When the problem of problem_reason or apply_failed began; it keeps its last value once neither holds.
ALTER TABLE placements ADD COLUMN problem_since TIMESTAMPTZ;

UPDATE placements SET problem_since = COALESCE(status_updated_at, updated_at) WHERE problem_reason <> '' OR apply_failed;

-- From the volume's backup report: since when the last attempts failed, NULL once one succeeds, and the time of the
-- newest daily backup.
ALTER TABLE placements
    ADD COLUMN backup_failing_since TIMESTAMPTZ,
    ADD COLUMN last_daily_backup_at TIMESTAMPTZ;

UPDATE placements p SET
    backup_failing_since = (b.report->'failure'->>'failedAt')::timestamptz,
    last_daily_backup_at = (
        SELECT max((backup->>'createdAt')::timestamptz) FROM jsonb_array_elements(b.report->'backups') backup
        WHERE NOT COALESCE((backup->>'manual')::boolean, false)
    )
FROM volume_backups b WHERE b.resource_id = p.resource_id AND b.environment_id = p.environment_id;

-- Since when the cluster makes backups of its volumes, NULL while it makes none.
ALTER TABLE clusters ADD COLUMN volume_backups_since TIMESTAMPTZ;

UPDATE clusters SET volume_backups_since = NOW() WHERE volume_backups;

CREATE INDEX idx_placements_problem ON placements (cluster_id)
WHERE
    (problem_reason <> '' OR apply_failed) AND NOT desired_deleted;

-- The volumes of each cluster and the sizes of their disks.
CREATE INDEX idx_placements_volumes ON placements (cluster_id) INCLUDE (volume_size_gib)
WHERE
    volume_size_gib IS NOT NULL AND NOT desired_deleted;

CREATE INDEX idx_placements_backup_failing ON placements (cluster_id)
WHERE
    backup_failing_since IS NOT NULL AND NOT desired_deleted;

CREATE INDEX idx_placements_last_daily_backup ON placements (cluster_id, last_daily_backup_at)
WHERE
    backup_failing_since IS NULL AND volume_size_gib > 0 AND NOT desired_deleted;

-- What is wrong with each volume and bucket as its cluster last reported it, one row per problem; placement_id is the
-- placement whose report says so. Volumes that are being deleted, suspended organizations and removed clusters have none.
CREATE VIEW storage_problems AS
SELECT found.*, r.name, r.type AS kind, w.org_id, o.name AS org_name, r.workspace_id, w.name AS workspace_name
FROM (
    SELECT CASE
               WHEN r.type = 'bucket' THEN 'bucket_not_ready'
               WHEN disk.gone AND p.problem_reason = 'volume_not_ready' THEN 'volume_lost'
               WHEN p.volume_disk_since IS NOT NULL THEN 'volume_not_updated'
               WHEN re.spec ? 'restoreFrom' THEN 'restore_failed'
               ELSE 'volume_not_created'
           END AS problem,
           p.id AS placement_id, p.cluster_id, p.region, p.resource_id, p.environment_id, p.problem_since AS since
    FROM placements p
    JOIN resources r ON r.id = p.resource_id AND r.type IN ('volume', 'bucket')
    JOIN resource_environments re ON re.resource_id = p.resource_id AND re.environment_id = p.environment_id
    -- A volume that had a disk and reports no size has lost it.
    CROSS JOIN LATERAL (SELECT p.volume_disk_since IS NOT NULL AND p.volume_size_gib IS NULL AS gone) disk
    WHERE (p.problem_reason <> '' OR p.apply_failed) AND NOT p.desired_deleted
    UNION ALL
    -- A service that no server can run with its volume.
    SELECT 'volume_unreachable', p.id, p.cluster_id, p.region, m.volume_id, p.environment_id, p.problem_since
    FROM placements p
    JOIN volume_mounts m ON m.resource_id = p.resource_id AND m.environment_id = p.environment_id
    WHERE p.problem_reason = 'unschedulable' AND NOT p.desired_deleted
    UNION ALL
    -- A volume without a disk reports its failed restore the same way, and is restore_failed already.
    SELECT 'backup_failed', p.id, p.cluster_id, p.region, p.resource_id, p.environment_id, p.backup_failing_since
    FROM placements p
    JOIN clusters c ON c.id = p.cluster_id AND c.volume_backups
    WHERE p.backup_failing_since IS NOT NULL AND NOT p.desired_deleted AND p.volume_disk_since IS NOT NULL
    UNION ALL
    -- Two days without a daily backup, counted from the last one or, for a volume without one, from its disk, and
    -- never from before the cluster made backups.
    SELECT 'backup_overdue', p.id, p.cluster_id, p.region, p.resource_id, p.environment_id,
           GREATEST(p.last_daily_backup_at, c.volume_backups_since)
    FROM placements p
    JOIN clusters c ON c.id = p.cluster_id AND c.volume_backups_since < NOW() - INTERVAL '2 days'
    WHERE p.backup_failing_since IS NULL AND p.volume_size_gib > 0 AND NOT p.desired_deleted
      AND p.last_daily_backup_at < NOW() - INTERVAL '2 days'
    UNION ALL
    SELECT 'backup_overdue', p.id, p.cluster_id, p.region, p.resource_id, p.environment_id,
           GREATEST(p.volume_disk_since, c.volume_backups_since)
    FROM placements p
    JOIN clusters c ON c.id = p.cluster_id AND c.volume_backups_since < NOW() - INTERVAL '2 days'
    JOIN volume_backups b ON b.resource_id = p.resource_id AND b.environment_id = p.environment_id
    WHERE p.backup_failing_since IS NULL AND p.volume_size_gib > 0 AND NOT p.desired_deleted
      AND p.last_daily_backup_at IS NULL AND p.volume_disk_since < NOW() - INTERVAL '2 days'
) found
JOIN resource_environments re ON re.resource_id = found.resource_id AND re.environment_id = found.environment_id
    AND re.volume_delete_after IS NULL
JOIN resources r ON r.id = found.resource_id
JOIN workspaces w ON w.id = r.workspace_id
-- The LIMIT looks each organization up by its key. PostgreSQL may read every organization for each row of a plain join.
JOIN LATERAL (SELECT name, suspended_at FROM organizations WHERE id = w.org_id LIMIT 1) o ON o.suspended_at IS NULL
JOIN clusters c ON c.id = found.cluster_id AND c.removed_at IS NULL;

-- What each cluster held when it was last counted. backups_off is whether it held a volume of somebody and made no
-- backups. problems has one {problem, count, examples} per problem of the view
-- that a volume or bucket of the cluster has; examples names up to two, the oldest first.
CREATE TABLE cluster_storage (
    cluster_id  UUID PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    volumes     BIGINT NOT NULL DEFAULT 0,
    volume_gib  BIGINT NOT NULL DEFAULT 0,
    buckets     BIGINT NOT NULL DEFAULT 0,
    backups_off BOOLEAN NOT NULL DEFAULT false,
    problems    JSONB NOT NULL DEFAULT '[]',
    counted_at  TIMESTAMPTZ,
    failed_at   TIMESTAMPTZ
);

-- +goose Down
DROP TABLE cluster_storage;
DROP VIEW storage_problems;
DROP INDEX idx_placements_last_daily_backup;
DROP INDEX idx_placements_backup_failing;
DROP INDEX idx_placements_volumes;
DROP INDEX idx_placements_problem;
ALTER TABLE clusters DROP COLUMN volume_backups_since;
ALTER TABLE placements ADD COLUMN volume_had_disk BOOLEAN NOT NULL DEFAULT false;
UPDATE placements SET volume_had_disk = volume_disk_since IS NOT NULL;

ALTER TABLE placements ALTER COLUMN volume_promised_bytes SET EXPRESSION AS (
    CASE WHEN desired_deleted THEN volume_size_gib * 1073741824::bigint
         WHEN volume_had_disk AND volume_size_gib IS NULL THEN NULL
         WHEN desired_spec->'app_spec' ? 'volumeSpec' THEN memory_bytes(desired_spec #>> '{app_spec,volumeSpec,size}')
    END);

ALTER TABLE placements
    DROP COLUMN last_daily_backup_at,
    DROP COLUMN backup_failing_since,
    DROP COLUMN problem_since,
    DROP COLUMN volume_disk_since;
