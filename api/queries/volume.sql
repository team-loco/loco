-- name: LockVolume :one
-- The volume in one environment with its placement and whether that cluster takes deploys. The lock
-- on its settings orders attaching, resizing, deleting and restoring it.
SELECT r.id, r.slug, r.name, re.spec, re.revision, re.volume_delete_after, p.cluster_id, COALESCE(p.region, '')::text AS region,
       (cluster_is_eligible(c.is_active, c.removed_at, h.health_status, h.last_heartbeat,
           sqlc.arg(silent_after_seconds)::float8) IS TRUE)::boolean AS cluster_available,
       COALESCE(c.volumes, false)::boolean AS cluster_volumes, c.volume_largest_free_bytes
FROM resource_environments re
JOIN resources r ON r.id = re.resource_id
LEFT JOIN placements p ON p.resource_id = re.resource_id AND p.environment_id = re.environment_id
    AND NOT p.desired_deleted
LEFT JOIN clusters c ON c.id = p.cluster_id
LEFT JOIN cluster_heartbeats h ON h.cluster_id = p.cluster_id
WHERE re.resource_id = sqlc.arg(volume_id) AND re.environment_id = sqlc.arg(environment_id) AND r.type = 'volume'
FOR NO KEY UPDATE OF re;

-- name: AttachVolume :exec
-- Fails on uniq_volume_mounts_volume while another resource has the volume.
INSERT INTO volume_mounts (resource_id, environment_id, volume_id)
VALUES ($1, $2, $3)
ON CONFLICT (resource_id, environment_id) DO UPDATE SET volume_id = EXCLUDED.volume_id;

-- name: ListVolumeUsers :many
SELECT m.volume_id, m.environment_id, r.id, r.slug, r.name, r.type FROM volume_mounts m
JOIN resources r ON r.id = m.resource_id
WHERE m.volume_id = ANY(sqlc.arg(volume_ids)::uuid[]);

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

-- name: GetAttachedVolumeID :one
SELECT volume_id FROM volume_mounts WHERE resource_id = $1 AND environment_id = $2;

-- name: DetachVolume :exec
DELETE FROM volume_mounts WHERE resource_id = $1 AND environment_id = $2;

-- name: GetVolumeUser :one
SELECT r.id, r.slug, r.name, r.type FROM volume_mounts m
JOIN resources r ON r.id = m.resource_id
WHERE m.volume_id = $1 AND m.environment_id = $2;

-- name: LockOrgVolumeStorage :exec
-- Orders the transactions that create or grow an organization's volumes.
SELECT pg_advisory_xact_lock(sqlc.arg(class)::int, hashtext(sqlc.arg(org_id)::uuid::text));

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
