-- name: LockVolume :one
-- The volume in one environment with its placement and whether that cluster takes deploys. The lock
-- on its settings orders attaching, resizing, deleting and restoring it.
SELECT r.id, r.slug, r.name, re.spec, re.revision, re.volume_delete_after, p.cluster_id, COALESCE(p.region, '')::text AS region,
       (cluster_is_eligible(c.is_active, c.removed_at, h.health_status, h.last_heartbeat,
           sqlc.arg(silent_after_seconds)::float8) IS TRUE)::boolean AS cluster_available,
       COALESCE(c.volumes, false)::boolean AS cluster_volumes, c.volume_largest_free_bytes, p.volume_size_gib
FROM resource_environments re
JOIN resources r ON r.id = re.resource_id
LEFT JOIN placements p ON p.resource_id = re.resource_id AND p.environment_id = re.environment_id
    AND NOT p.desired_deleted
LEFT JOIN clusters c ON c.id = p.cluster_id
LEFT JOIN cluster_heartbeats h ON h.cluster_id = p.cluster_id
WHERE re.resource_id = sqlc.arg(volume_id) AND re.environment_id = sqlc.arg(environment_id) AND r.type = 'volume'
FOR NO KEY UPDATE OF re;

-- name: ListEnvironmentVolumes :many
-- The volumes of an environment as LockVolume reads one, without the lock.
SELECT r.id, r.slug, re.volume_delete_after, p.cluster_id, COALESCE(p.region, '')::text AS region,
       (cluster_is_eligible(c.is_active, c.removed_at, h.health_status, h.last_heartbeat,
           sqlc.arg(silent_after_seconds)::float8) IS TRUE)::boolean AS cluster_available,
       COALESCE(c.volumes, false)::boolean AS cluster_volumes, c.volume_largest_free_bytes, p.volume_size_gib
FROM resource_environments re
JOIN resources r ON r.id = re.resource_id
LEFT JOIN placements p ON p.resource_id = re.resource_id AND p.environment_id = re.environment_id
    AND NOT p.desired_deleted
LEFT JOIN clusters c ON c.id = p.cluster_id
LEFT JOIN cluster_heartbeats h ON h.cluster_id = p.cluster_id
WHERE re.environment_id = sqlc.arg(environment_id) AND r.type = 'volume'
ORDER BY r.slug;

-- name: SaveVolumeBackups :exec
-- An unchanged report writes nothing. A volume that lost its disk reports no copies until the next one, and keeps the
-- ones it had. Stores nothing for a volume that has been deleted.
WITH saved AS (
    INSERT INTO volume_backups AS b (resource_id, environment_id, report)
    SELECT re.resource_id, re.environment_id, jsonb_build_object('backups', '[]'::jsonb) || sqlc.arg(report)::jsonb
    FROM resource_environments re
    JOIN resources r ON r.id = re.resource_id
    WHERE re.resource_id = sqlc.arg(resource_id) AND re.environment_id = sqlc.arg(environment_id) AND r.type = 'volume'
    ON CONFLICT (resource_id, environment_id) DO UPDATE
    SET report = jsonb_build_object('backups', b.report->'backups') || sqlc.arg(report)::jsonb, reported_at = NOW()
    WHERE b.report IS DISTINCT FROM jsonb_build_object('backups', b.report->'backups') || sqlc.arg(report)::jsonb
), reported AS (
    SELECT p.id, CASE WHEN f.failed_at IS NOT NULL THEN COALESCE(p.backup_failing_since, f.failed_at) END AS failing_since,
           COALESCE(f.made_at, p.last_daily_backup_at) AS made_at
    FROM placements p
    CROSS JOIN (
        SELECT (sqlc.arg(report)::jsonb->'failure'->>'failedAt')::timestamptz AS failed_at,
               (SELECT max((backup->>'createdAt')::timestamptz)
                FROM jsonb_array_elements(sqlc.arg(report)::jsonb->'backups') backup
                WHERE NOT COALESCE((backup->>'manual')::boolean, false)) AS made_at
    ) f
    WHERE p.id = sqlc.arg(placement_id)
)
UPDATE placements p
SET backup_failing_since = reported.failing_since, last_daily_backup_at = reported.made_at
FROM reported
WHERE p.id = reported.id
  AND (p.backup_failing_since, p.last_daily_backup_at) IS DISTINCT FROM (reported.failing_since, reported.made_at);

-- name: GetVolumeBackups :one
-- report is NULL while the region has never reported. The cluster that holds the volume can be gone.
SELECT b.report, COALESCE(c.volume_backups, false)::boolean AS enabled,
       b.reported_at, h.last_heartbeat, p.volume_backup_requested_at AS requested_at
FROM resource_environments re
JOIN resources r ON r.id = re.resource_id
LEFT JOIN volume_backups b ON b.resource_id = re.resource_id AND b.environment_id = re.environment_id
LEFT JOIN placements p ON p.resource_id = re.resource_id AND p.environment_id = re.environment_id
    AND NOT p.desired_deleted
LEFT JOIN clusters c ON c.id = p.cluster_id
LEFT JOIN cluster_heartbeats h ON h.cluster_id = p.cluster_id
WHERE re.resource_id = sqlc.arg(volume_id) AND re.environment_id = sqlc.arg(environment_id) AND r.type = 'volume';

-- name: GetVolumeRestoredFrom :one
-- A volume of the environment that waits for a backup of the given one: its region has not reported its backups yet,
-- which it does once the files are there.
SELECT r.slug
FROM resource_environments re
JOIN resources r ON r.id = re.resource_id
WHERE re.environment_id = sqlc.arg(environment_id) AND r.type = 'volume'
  AND re.spec->'restoreFrom'->>'volumeId' = sqlc.arg(volume_id)::uuid::text
  AND NOT EXISTS (SELECT 1 FROM volume_backups b
      WHERE b.resource_id = re.resource_id AND b.environment_id = re.environment_id)
ORDER BY r.slug
LIMIT 1;

-- name: ListReportedVolumes :many
-- The volumes whose region has reported their backups, which a restored one does once its files are there.
SELECT resource_id, environment_id FROM volume_backups WHERE resource_id = ANY(sqlc.arg(volume_ids)::uuid[]);

-- name: AttachVolume :execrows
-- Attaches nothing when the volume does not exist in the environment or is being deleted, and fails on
-- uniq_volume_mounts_volume while another resource has it. The lock on its settings orders this with
-- a delete.
INSERT INTO volume_mounts (resource_id, environment_id, volume_id)
SELECT sqlc.arg(resource_id)::uuid, re.environment_id, re.resource_id
FROM resource_environments re
JOIN resources r ON r.id = re.resource_id
WHERE re.resource_id = sqlc.arg(volume_id) AND re.environment_id = sqlc.arg(environment_id)
  AND r.type = 'volume' AND re.volume_delete_after IS NULL
FOR NO KEY UPDATE OF re
ON CONFLICT (resource_id, environment_id) DO UPDATE SET volume_id = EXCLUDED.volume_id;

-- name: DetachVolume :exec
DELETE FROM volume_mounts WHERE resource_id = $1 AND environment_id = $2;

-- name: GetAttachedVolume :one
-- The volume attached to a service or job in an environment, where its disk is, and the stored
-- settings of the service or job.
SELECT m.volume_id, v.slug, p.region, p.cluster_id, u.type AS user_type, re.spec AS user_spec
FROM volume_mounts m
JOIN resources v ON v.id = m.volume_id
JOIN placements p ON p.resource_id = m.volume_id AND p.environment_id = m.environment_id AND NOT p.desired_deleted
JOIN resources u ON u.id = m.resource_id
JOIN resource_environments re ON re.resource_id = m.resource_id AND re.environment_id = m.environment_id
WHERE m.resource_id = $1 AND m.environment_id = $2;

-- name: GetRunningReplica :one
-- The version and size of the replica a service runs on the cluster and its node: of the reported one that holds a
-- node, a ready one first, or while none is reported of the newest version that started there, without a
-- node. No row when the reported replicas hold no node.
WITH observed AS (
    SELECT o.replicas FROM placement_observations o
    WHERE o.resource_id = sqlc.arg(resource_id) AND o.environment_id = sqlc.arg(environment_id)
      AND o.cluster_id = sqlc.arg(cluster_id) AND jsonb_array_length(o.replicas) > 0
), running AS (
    (SELECT (replica->>'deployment_id')::uuid AS deployment_id, replica->>'node' AS node
     FROM observed CROSS JOIN LATERAL jsonb_array_elements(observed.replicas) AS replica
     WHERE replica->>'node' <> '' AND replica->>'deployment_id' <> ''
       AND replica->>'state' NOT IN ('Stopped', 'Killed')
     ORDER BY replica->>'ready' DESC NULLS LAST LIMIT 1)
    UNION ALL
    (SELECT d.id, '' FROM deployment_requests d
     JOIN deployment_regions dr ON dr.deployment_id = d.id AND dr.cluster_id = sqlc.arg(cluster_id)
     WHERE d.resource_id = sqlc.arg(resource_id) AND d.environment_id = sqlc.arg(environment_id)
       AND dr.started_at IS NOT NULL AND NOT EXISTS (SELECT 1 FROM observed)
     ORDER BY d.created_at DESC, d.id DESC LIMIT 1)
)
SELECT COALESCE(d.spec->'regions'->c.region->>'cpu', '')::text AS cpu,
       COALESCE(d.spec->'regions'->c.region->>'memory', '')::text AS memory, running.node::text AS node, d.id AS deployment_id
FROM running
JOIN deployment_requests d ON d.id = running.deployment_id
JOIN clusters c ON c.id = sqlc.arg(cluster_id);

-- name: ListVolumeUsers :many
-- The services and jobs that hold each volume: attached is true for the one whose settings name it, and
-- false for one whose older version may still run with it. That is the newest version placed with the
-- volume since the cluster last confirmed a removal, until a later version has started there, and any
-- version that an unfinished job run executes or the cluster still has a Job of. One that is removed from the
-- environment holds nothing: its cluster stops it, as it does a deleted one.
SELECT held.volume_id, held.environment_id, held.attached, r.id, r.slug, r.name, r.type FROM (
    SELECT m.volume_id, m.environment_id, m.resource_id, true AS attached FROM volume_mounts m
    WHERE m.volume_id = ANY(sqlc.arg(volume_ids)::uuid[])
    UNION
    SELECT v.resource_id, v.environment_id, last.resource_id, false
    FROM placements v
    CROSS JOIN LATERAL (
        SELECT d.id, d.resource_id, d.created_at FROM deployment_requests d
        JOIN placements p ON p.resource_id = d.resource_id AND p.environment_id = d.environment_id
            AND p.cluster_id = v.cluster_id AND p.deployment_id IS NOT NULL
        WHERE d.spec ? 'volume' AND d.spec->'volume'->>'volumeId' = v.resource_id::text
          AND d.environment_id = v.environment_id
          AND (p.deployment_id = d.id OR EXISTS (SELECT 1 FROM deployment_region_results r
              WHERE r.deployment_id = d.id AND r.cluster_id = v.cluster_id AND r.placed_at >= p.created_at))
        ORDER BY d.created_at DESC, d.id DESC LIMIT 1
    ) last
    WHERE v.resource_id = ANY(sqlc.arg(volume_ids)::uuid[])
      AND NOT EXISTS (
          SELECT 1 FROM deployment_requests later
          WHERE later.resource_id = last.resource_id AND later.environment_id = v.environment_id
            AND (later.created_at, later.id) > (last.created_at, last.id)
            AND (EXISTS (SELECT 1 FROM placements p WHERE p.deployment_id = later.id
                     AND p.cluster_id = v.cluster_id AND p.started_at IS NOT NULL)
                 OR EXISTS (SELECT 1 FROM deployment_region_results r WHERE r.deployment_id = later.id
                     AND r.cluster_id = v.cluster_id AND r.started_at IS NOT NULL))
      )
    UNION
    SELECT v.resource_id, v.environment_id, d.resource_id, false
    FROM placements v
    JOIN deployment_requests d ON d.spec ? 'volume' AND d.spec->'volume'->>'volumeId' = v.resource_id::text
        AND d.environment_id = v.environment_id
    WHERE v.resource_id = ANY(sqlc.arg(volume_ids)::uuid[]) AND EXISTS (
        SELECT 1 FROM job_runs run WHERE run.deployment_id = d.id AND run.outcome IN ('pending', 'running')
        UNION ALL
        SELECT 1 FROM placements p WHERE p.resource_id = d.resource_id AND p.environment_id = d.environment_id
          AND d.id = ANY(p.job_held_deployment_ids))
) held
JOIN resources r ON r.id = held.resource_id
JOIN resource_environments re ON re.resource_id = held.resource_id AND re.environment_id = held.environment_id
ORDER BY held.volume_id, held.environment_id, held.attached DESC, r.id;

-- name: ListMountedVolumes :many
-- The volume each of the services and jobs mounts in each environment.
SELECT m.resource_id, m.environment_id, m.volume_id, v.name AS volume_name
FROM volume_mounts m
JOIN resources v ON v.id = m.volume_id
WHERE m.resource_id = ANY(sqlc.arg(resource_ids)::uuid[]);

-- name: ListReadableVolumes :many
-- The volumes among filter_resource_ids in the environment that the caller can read.
SELECT r.id, r.workspace_id
FROM resource_environments re
JOIN resources r ON r.id = re.resource_id
JOIN workspaces w ON w.id = r.workspace_id
WHERE re.environment_id = sqlc.arg(environment_id) AND re.resource_id = ANY(sqlc.arg(filter_resource_ids)::uuid[])
  AND r.type = 'volume'
  AND (sqlc.arg(system_read)::bool
       OR w.org_id = ANY(sqlc.arg(organization_ids)::uuid[])
       OR w.id = ANY(sqlc.arg(workspace_ids)::uuid[])
       OR r.id = ANY(sqlc.arg(resource_ids)::uuid[]));

-- name: ListReadableEnvironmentVolumes :many
-- Every volume of the environment that the caller can read, with its stored size. It starts at the environment's
-- workspace, which holds its volumes.
SELECT r.id, r.workspace_id, r.name, COALESCE((re.spec->>'sizeGib')::int, 0)::int AS size_gib, re.volume_delete_after
FROM environments e
JOIN workspaces w ON w.id = e.workspace_id
JOIN resources r ON r.workspace_id = w.id AND r.type = 'volume'
JOIN resource_environments re ON re.resource_id = r.id AND re.environment_id = e.id
WHERE e.id = sqlc.arg(environment_id)
  AND (sqlc.arg(system_read)::bool
       OR w.org_id = ANY(sqlc.arg(organization_ids)::uuid[])
       OR w.id = ANY(sqlc.arg(workspace_ids)::uuid[])
       OR r.id = ANY(sqlc.arg(resource_ids)::uuid[]));

-- name: DeleteResourceEnvironmentDeployments :exec
DELETE FROM deployment_requests WHERE resource_id = $1 AND environment_id = $2;

-- name: SetVolumeDeleteAfter :exec
UPDATE resource_environments SET volume_delete_after = sqlc.narg(delete_after), updated_at = NOW()
WHERE resource_id = sqlc.arg(volume_id) AND environment_id = sqlc.arg(environment_id);

-- name: ListDueVolumes :many
-- The volumes whose retention has passed by now that come after the given one in deletion order.
SELECT resource_id, environment_id, volume_delete_after::timestamptz AS delete_after FROM resource_environments
WHERE volume_delete_after <= sqlc.arg(now)::timestamptz
  AND (volume_delete_after, resource_id, environment_id) >
      (sqlc.arg(after_delete_after)::timestamptz, sqlc.arg(after_resource_id)::uuid, sqlc.arg(after_environment_id)::uuid)
ORDER BY volume_delete_after, resource_id, environment_id
LIMIT sqlc.arg(max_volumes);

-- name: ListReportedVolumeSizes :many
SELECT resource_id, environment_id, volume_size_gib FROM placements
WHERE resource_id = ANY(sqlc.arg(volume_ids)::uuid[]) AND NOT desired_deleted AND volume_size_gib IS NOT NULL;

-- name: ListClusterVolumeRoom :many
-- The largest volume, or growth of one, that fits in each cluster whose volumes share a pool on every server: the room
-- of the roomiest server, or what the servers with room have not promised beside the volumes that wait for a disk or a
-- larger one when that is less. Returns no row for any other cluster.
SELECT h.cluster_id, GREATEST(0, LEAST(servers.largest,
           servers.unpromised - GREATEST(0, promised.bytes - h.volume_placed_bytes)))::bigint AS room_bytes
FROM cluster_heartbeats h
CROSS JOIN LATERAL (
    SELECT COALESCE(max((pool->>'room')::bigint), 0) AS largest,
           COALESCE(sum((pool->>'size')::bigint - (pool->>'reserve')::bigint - (pool->>'promised')::bigint)
               FILTER (WHERE (pool->>'room')::bigint > 0), 0) AS unpromised
    FROM jsonb_array_elements(h.volume_pools) AS pool
) servers
CROSS JOIN LATERAL (
    SELECT COALESCE(sum(p.volume_promised_bytes), 0) AS bytes FROM placements p
    WHERE p.cluster_id = h.cluster_id AND p.volume_promised_bytes IS NOT NULL
) promised
WHERE h.cluster_id = ANY(sqlc.arg(cluster_ids)::uuid[]) AND h.volume_pools IS NOT NULL;

-- name: SumOrgVolumeSize :one
SELECT COALESCE(sum((re.spec->>'sizeGib')::bigint), 0)::bigint AS size_gib
FROM workspaces w
JOIN resources r ON r.workspace_id = w.id
JOIN resource_environments re ON re.resource_id = r.id
WHERE w.org_id = $1 AND r.type = 'volume';

-- name: ListHeldVolumes :many
-- The volumes of an environment, a workspace or an organization whose disks Loco keeps, leaving out
-- those of preview environments.
SELECT r.slug, e.slug AS environment_slug
FROM workspaces w
JOIN resources r ON r.workspace_id = w.id
JOIN resource_environments re ON re.resource_id = r.id
JOIN environments e ON e.id = re.environment_id
WHERE (w.id = sqlc.narg(workspace_id)::uuid OR w.org_id = sqlc.narg(org_id)::uuid)
  AND (sqlc.narg(environment_id)::uuid IS NULL OR e.id = sqlc.narg(environment_id)::uuid)
  AND r.type = 'volume' AND e.kind = 'standard'
ORDER BY r.slug, e.slug
LIMIT 10;
