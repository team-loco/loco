-- Cluster queries for agent operations

-- name: UpdateClusterAgentInfo :exec
UPDATE clusters
SET agent_version = $2,
    role = sqlc.arg(role),
    domains = CASE WHEN sqlc.arg(gateway_unread)::boolean THEN domains ELSE sqlc.arg(domains)::text[] END,
    object_store = sqlc.arg(object_store),
    object_store_hostname = sqlc.arg(object_store_hostname),
    volumes = sqlc.arg(volumes),
    volume_backups = sqlc.arg(volume_backups),
    volume_largest_free_bytes = CASE WHEN sqlc.arg(volume_room_unread)::boolean THEN volume_largest_free_bytes
                                     ELSE sqlc.narg(volume_largest_free_bytes)::bigint END,
    volume_backups_since = CASE WHEN sqlc.arg(volume_backups)
        THEN COALESCE(clusters.volume_backups_since, NOW()) END,
    gateway_addresses = CASE WHEN sqlc.arg(gateway_unread)::boolean THEN gateway_addresses
                             ELSE sqlc.arg(gateway_addresses)::text[] END,
    platforms = CASE WHEN sqlc.arg(has_capacity)::boolean THEN sqlc.arg(platforms)::text[] ELSE platforms END,
    updated_at = NOW()
WHERE id = $1;

-- name: CreateClusterHeartbeat :one
-- Inserts the cluster's first heartbeat and reports created. A concurrent first heartbeat waits for this one's
-- commit. Returns nothing for a removed cluster or a superseded stream; the share lock holds off a new stream
-- until the heartbeat commits.
WITH target AS (
    SELECT id, name, region, is_active FROM clusters
    WHERE id = sqlc.arg(id) AND removed_at IS NULL AND sync_generation = sqlc.arg(generation)
    FOR SHARE
), inserted AS (
    INSERT INTO cluster_heartbeats (cluster_id, last_heartbeat, health_status)
    SELECT id, clock_timestamp(), sqlc.arg(health_status)::text FROM target
    ON CONFLICT (cluster_id) DO NOTHING
    RETURNING cluster_id
)
SELECT target.name, target.region, target.is_active, EXISTS (SELECT 1 FROM inserted)::boolean AS created
FROM target;

-- name: LockClusterHeartbeat :one
SELECT health_status, last_heartbeat, silent_since FROM cluster_heartbeats WHERE cluster_id = $1 FOR UPDATE;

-- name: RecordClusterHeartbeat :one
-- Stamps the heartbeat with the database clock under the row lock, so the time never moves backwards, and ends
-- any silence mark.
UPDATE cluster_heartbeats
SET last_heartbeat = GREATEST(last_heartbeat, clock_timestamp()),
    health_status = sqlc.arg(health_status)::text,
    silent_since = NULL
WHERE cluster_id = sqlc.arg(id)
RETURNING last_heartbeat;

-- name: MarkSilentClusters :many
-- Marks each active cluster whose last heartbeat, or whose agent's join when it has sent none, is older than
-- silent_after_seconds on the database clock, the clock both are stamped with, and returns it once. The cluster rows
-- are share-locked first, so a pause or removal either commits before and excludes the cluster, or waits for this
-- transaction. A heartbeat that commits meanwhile leaves its cluster unmarked.
WITH due AS (
    SELECT c.id, c.name, c.region, COALESCE(h.last_heartbeat, c.join_token_used_at) AS since
    FROM clusters c LEFT JOIN cluster_heartbeats h ON h.cluster_id = c.id
    WHERE c.removed_at IS NULL AND c.is_active
      AND h.silent_since IS NULL
      AND COALESCE(h.last_heartbeat, c.join_token_used_at)
          < clock_timestamp() - make_interval(secs => sqlc.arg(silent_after_seconds)::float8)
    ORDER BY c.id
    FOR SHARE OF c
), marked AS (
    INSERT INTO cluster_heartbeats AS h (cluster_id, silent_since)
    SELECT id, since FROM due
    ON CONFLICT (cluster_id) DO UPDATE SET silent_since = h.last_heartbeat
    WHERE h.silent_since IS NULL
      AND h.last_heartbeat < clock_timestamp() - make_interval(secs => sqlc.arg(silent_after_seconds)::float8)
    RETURNING cluster_id
)
SELECT due.id, due.name, due.region FROM due JOIN marked ON marked.cluster_id = due.id;

-- name: UpdateClusterReport :exec
-- Matches only a changed report from the current stream; an unchanged one takes no lock on the cluster. An agent
-- that has not read its Gateway yet leaves the stored domains and addresses.
UPDATE clusters
SET role = sqlc.arg(role)::cluster_role,
    domains = CASE WHEN sqlc.arg(gateway_unread)::boolean THEN domains ELSE sqlc.arg(domains)::text[] END,
    object_store = sqlc.arg(object_store),
    object_store_hostname = sqlc.arg(object_store_hostname),
    volumes = sqlc.arg(volumes),
    volume_backups = sqlc.arg(volume_backups),
    volume_largest_free_bytes = CASE WHEN sqlc.arg(volume_room_unread)::boolean THEN volume_largest_free_bytes
                                     ELSE sqlc.narg(volume_largest_free_bytes)::bigint END,
    volume_backups_since = CASE WHEN sqlc.arg(volume_backups)
        THEN COALESCE(clusters.volume_backups_since, NOW()) END,
    gateway_addresses = CASE WHEN sqlc.arg(gateway_unread)::boolean THEN gateway_addresses
                             ELSE sqlc.arg(gateway_addresses)::text[] END,
    platforms = CASE WHEN sqlc.arg(has_capacity)::boolean THEN sqlc.arg(platforms)::text[] ELSE platforms END,
    updated_at = NOW()
WHERE id = sqlc.arg(id) AND removed_at IS NULL AND sync_generation = sqlc.arg(generation)
  AND (role, domains, object_store, object_store_hostname, volumes, volume_backups, volume_largest_free_bytes,
       gateway_addresses, platforms) IS DISTINCT FROM
      (sqlc.arg(role)::cluster_role,
       CASE WHEN sqlc.arg(gateway_unread)::boolean THEN domains ELSE sqlc.arg(domains)::text[] END,
       sqlc.arg(object_store)::boolean,
       sqlc.arg(object_store_hostname)::text,
       sqlc.arg(volumes)::boolean,
       sqlc.arg(volume_backups)::boolean,
       CASE WHEN sqlc.arg(volume_room_unread)::boolean THEN volume_largest_free_bytes
            ELSE sqlc.narg(volume_largest_free_bytes)::bigint END,
       CASE WHEN sqlc.arg(gateway_unread)::boolean THEN gateway_addresses ELSE sqlc.arg(gateway_addresses)::text[] END,
       CASE WHEN sqlc.arg(has_capacity)::boolean THEN sqlc.arg(platforms)::text[] ELSE platforms END);

-- name: DeleteClusterHeartbeat :exec
DELETE FROM cluster_heartbeats WHERE cluster_id = $1;

-- name: GetClusterRole :one
SELECT role FROM clusters WHERE id = $1;

-- name: GetClusterByID :one
SELECT id, name, region, provider, is_active, is_default, endpoint, health_status,
       last_heartbeat, agent_version, created_at, updated_at
FROM clusters LEFT JOIN cluster_heartbeats ON cluster_id = id
WHERE id = $1;

-- name: CreateCluster :exec
INSERT INTO clusters (name, region, provider, is_active, is_default, id)
VALUES (sqlc.arg(name), sqlc.arg(region), 'kubernetes', true, false,
        sqlc.arg(id))
ON CONFLICT (id) DO NOTHING;

-- name: LockClusterRegistration :one
SELECT id, name, region, removed_at, agent_public_key
FROM clusters WHERE id = $1 FOR UPDATE;

-- name: SetClusterJoinToken :one
UPDATE clusters
SET join_token_hash = sqlc.arg(join_token_hash),
    join_token_expires_at = sqlc.arg(join_token_expires_at),
    join_token_used_at = NULL,
    updated_at = NOW()
WHERE id = sqlc.arg(id) AND removed_at IS NULL
RETURNING id;

-- name: EnrollCluster :one
UPDATE clusters
SET agent_public_key = sqlc.arg(public_key),
    cluster_key = sqlc.arg(cluster_key),
    join_token_used_at = NOW(),
    sync_generation = sync_generation + 1,
    updated_at = NOW()
WHERE join_token_hash = sqlc.arg(join_token_hash)
  AND join_token_expires_at > NOW()
  AND removed_at IS NULL
  AND (cluster_key IS NULL OR cluster_key = sqlc.arg(cluster_key))
  AND (join_token_used_at IS NULL OR agent_public_key = sqlc.arg(public_key))
RETURNING id, name, region, cluster_key;

-- name: GetEnrolledCluster :one
SELECT id, name, region, cluster_key, agent_public_key FROM clusters
WHERE id = $1 AND removed_at IS NULL AND agent_public_key IS NOT NULL;

-- name: GetEnrolledClusterByKey :one
SELECT id, name, region, cluster_key, agent_public_key FROM clusters
WHERE cluster_key = $1 AND removed_at IS NULL AND agent_public_key IS NOT NULL;

-- name: RecordClusterAssertion :execrows
INSERT INTO cluster_assertions (cluster_id, jti, expires_at)
VALUES (sqlc.arg(cluster_id), sqlc.arg(jti), sqlc.arg(expires_at))
ON CONFLICT (cluster_id, jti) DO NOTHING;

-- name: DeleteExpiredClusterAssertions :exec
DELETE FROM cluster_assertions WHERE expires_at < NOW();

-- name: ListAdminClusters :many
SELECT id, cluster_key, name, region, is_active, removed_at, health_status,
       last_heartbeat, silent_since, agent_version, agent_public_key, role, domains,
       h.capacity_reported_at, h.reported_cpu_millicores, h.requested_cpu_millicores,
       h.reported_memory_bytes, h.requested_memory_bytes,
       h.capacity_pods, h.assigned_pods, h.running_pods, h.health_message, h.volume_pools
FROM clusters LEFT JOIN cluster_heartbeats h ON cluster_id = id
ORDER BY created_at, id;

-- name: LockClusterLifecycle :one
SELECT id, is_active, removed_at FROM clusters WHERE id = $1 FOR UPDATE;

-- name: LockAssignableCluster :one
SELECT id, role, platforms FROM clusters
WHERE id = $1 AND is_active = true AND removed_at IS NULL FOR SHARE;

-- name: UpdateClusterLifecycle :exec
UPDATE clusters
SET is_active = sqlc.arg(active),
    removed_at = CASE WHEN sqlc.arg(remove_cluster)::boolean THEN NOW()
                      WHEN sqlc.arg(restore_cluster)::boolean THEN NULL ELSE removed_at END,
    join_token_hash = CASE WHEN sqlc.arg(remove_cluster)::boolean THEN NULL ELSE join_token_hash END,
    sync_generation = sync_generation + CASE
        WHEN sqlc.arg(remove_cluster)::boolean OR sqlc.arg(restore_cluster)::boolean THEN 1 ELSE 0 END,
    updated_at = NOW()
WHERE id = sqlc.arg(id);

-- name: ListClusterWorkloads :many
SELECT p.id, 'placement'::text AS kind FROM placements p
WHERE p.cluster_id = $1
UNION ALL
SELECT l.deployment_id, 'deployment'::text AS kind FROM live_regions l
WHERE l.cluster_id = $1
UNION ALL
SELECT b.id, 'build'::text AS kind FROM builds b
WHERE b.cluster_id = $1 AND b.status IN ('queued', 'running')
ORDER BY kind, id;

-- name: ListClusterDomains :many
SELECT id, name, region, domains FROM clusters
WHERE id = ANY(sqlc.arg(ids)::uuid[])
ORDER BY region, name;

-- name: RecordClusterCapacity :exec
-- Runs under the heartbeat transaction/stream lock. A missing sample leaves the last sample's timestamp unchanged.
UPDATE cluster_heartbeats
SET health_message = sqlc.arg(health_message),
    capacity_reported_at = CASE WHEN sqlc.arg(has_capacity)::boolean THEN clock_timestamp() ELSE capacity_reported_at END,
    reported_cpu_millicores = CASE WHEN sqlc.arg(has_capacity)::boolean THEN sqlc.arg(cpu_allocatable)::bigint ELSE reported_cpu_millicores END,
    requested_cpu_millicores = CASE WHEN sqlc.arg(has_capacity)::boolean THEN sqlc.arg(cpu_requested)::bigint ELSE requested_cpu_millicores END,
    reported_memory_bytes = CASE WHEN sqlc.arg(has_capacity)::boolean THEN sqlc.arg(memory_allocatable)::bigint ELSE reported_memory_bytes END,
    requested_memory_bytes = CASE WHEN sqlc.arg(has_capacity)::boolean THEN sqlc.arg(memory_requested)::bigint ELSE requested_memory_bytes END,
    capacity_pods = CASE WHEN sqlc.arg(has_capacity)::boolean THEN sqlc.arg(pods_allocatable)::int ELSE capacity_pods END,
    assigned_pods = CASE WHEN sqlc.arg(has_capacity)::boolean THEN sqlc.arg(pods_assigned)::int ELSE assigned_pods END,
    running_pods = CASE WHEN sqlc.arg(has_capacity)::boolean THEN sqlc.arg(pods_running)::int ELSE running_pods END,
    capacity_nodes = CASE WHEN sqlc.arg(has_capacity)::boolean THEN sqlc.arg(nodes)::jsonb ELSE capacity_nodes END,
    volume_pools = CASE WHEN sqlc.arg(volume_room_unread)::boolean THEN volume_pools ELSE sqlc.narg(volume_pools)::jsonb END,
    volume_placed_bytes = CASE WHEN sqlc.arg(volume_room_unread)::boolean THEN volume_placed_bytes
                               ELSE sqlc.narg(volume_placed_bytes)::bigint END
WHERE cluster_id = sqlc.arg(id);

-- name: ListClusterAttention :many
SELECT l.deployment_id AS id, 'deployment'::text AS kind, l.resource_id, r.name AS resource_name,
       w.org_id, r.workspace_id, l.environment_id, e.slug AS environment_slug,
       CASE WHEN l.status = 'running' AND cardinality(rr.unserved_domains) > 0 THEN 'degraded' ELSE l.status::text END AS status,
       COALESCE(NULLIF(rr.problem->>'detail', ''), p.applied_error, '')::text AS message,
       COALESCE(rr.problem->>'reason', p.problem_reason, '')::text AS problem_reason,
       COALESCE(rr.problem->'facts', '{}'::jsonb)::jsonb AS problem_facts,
       COALESCE(rr.unserved_domains, ARRAY[]::text[]) AS unserved_domains, COALESCE(p.status_updated_at, d.created_at)::timestamptz AS updated_at
FROM live_regions l
JOIN deployments d ON d.id = l.deployment_id
JOIN resources r ON r.id = l.resource_id
JOIN workspaces w ON w.id = r.workspace_id
JOIN environments e ON e.id = l.environment_id
LEFT JOIN placements p ON p.deployment_id = l.deployment_id AND p.cluster_id = l.cluster_id
LEFT JOIN resource_region_inputs rr ON rr.deployment_id = l.deployment_id AND rr.cluster_id = l.cluster_id
WHERE l.cluster_id = sqlc.arg(cluster_id)
  AND (l.status IN ('failed', 'degraded') OR p.problem_reason <> '' OR p.apply_failed OR cardinality(rr.unserved_domains) > 0 OR rr.problem <> 'null'::jsonb)
UNION ALL
SELECT b.id, 'build'::text, b.resource_id, r.name, w.org_id, r.workspace_id, COALESCE(b.origin_environment_id, '00000000-0000-0000-0000-000000000000'::uuid),
       COALESCE(e.slug, '')::text, b.status::text, b.message, ''::text, '{}'::jsonb, ARRAY[]::text[], COALESCE(b.finished_at, b.started_at, b.created_at)::timestamptz
FROM builds b
JOIN resources r ON r.id = b.resource_id
JOIN workspaces w ON w.id = r.workspace_id
LEFT JOIN environments e ON e.id = b.origin_environment_id
WHERE b.cluster_id = sqlc.arg(cluster_id) AND b.status = 'failed'
  AND NOT EXISTS (SELECT 1 FROM builds newer WHERE newer.resource_id = b.resource_id
                  AND newer.origin_environment_id IS NOT DISTINCT FROM b.origin_environment_id AND (newer.created_at, newer.id) > (b.created_at, b.id))
ORDER BY updated_at DESC, id DESC
LIMIT sqlc.arg(row_limit);

-- name: LockClusterCapacity :exec
-- Orders the transactions of one class that take one cluster's free room.
SELECT pg_advisory_xact_lock(sqlc.arg(class)::int, hashtext(sqlc.arg(cluster_id)::uuid::text));

-- name: GetClusterCapacityReport :one
SELECT capacity_reported_at, capacity_nodes FROM cluster_heartbeats WHERE cluster_id = $1;

-- name: ListClusterCapacityHolds :many
-- The room admitted to the cluster that a capacity report taken at reported_at cannot show: live placements
-- handed to the cluster after it, or still waiting for their build. canceled_by names the resource and
-- environment whose next deploy cancels a placement that never started.
WITH holds AS (
    SELECT p.cluster_id, p.region, h.value AS hold
    FROM placements p CROSS JOIN LATERAL jsonb_array_elements(p.capacity_holds) AS h(value)
    WHERE p.cluster_id = sqlc.arg(cluster_id)
)
SELECT (h.hold->>'replicas')::int AS admitted_replicas, (h.hold->>'cpu')::bigint AS admitted_cpu_millicores,
       (h.hold->>'memory')::bigint AS admitted_memory_bytes, COALESCE(h.hold->>'node','')::text AS node,
       d.id AS deployment_id,
       COALESCE(d.spec->>'platform','')::text AS platform,
       (CASE WHEN r.started_at IS NULL AND r.status <> 'failed' THEN d.resource_id::text || '/' || d.environment_id::text ELSE '' END)::text AS canceled_by
FROM holds h JOIN deployment_requests d ON d.id = (h.hold->>'deploymentId')::uuid
JOIN deployment_regions r ON r.deployment_id = d.id AND r.region = h.region
WHERE (h.hold->>'replicas')::int > 0 AND r.status NOT IN ('canceled','superseded')
  AND ((h.hold->>'placedAt')::timestamptz IS NULL OR (h.hold->>'placedAt')::timestamptz > sqlc.arg(reported_at)::timestamptz);

-- name: ListReportedNodes :many
-- The nodes the clusters' agents listed in their latest capacity reports, and when each last became Ready.
SELECT h.cluster_id, (node->>'name')::text AS name,
       COALESCE((node->>'readySince')::timestamptz, 'epoch')::timestamptz AS ready_since
FROM cluster_heartbeats h
CROSS JOIN LATERAL jsonb_array_elements(h.capacity_nodes) AS node
WHERE h.cluster_id = ANY(sqlc.arg(cluster_ids)::uuid[]);

-- name: ListDNSClusters :many
-- The clusters that run apps on the platform and are not removed, in the order ListEligibleClusters picks a
-- region's cluster, each marked serving or not.
SELECT c.region, c.domains, c.object_store, c.object_store_hostname, c.gateway_addresses,
       COALESCE(cluster_is_serving(c.is_active, c.removed_at, h.last_heartbeat,
           sqlc.arg(silent_after_seconds)::float8), false)::boolean AS serving
FROM clusters c LEFT JOIN cluster_heartbeats h ON h.cluster_id = c.id
WHERE c.removed_at IS NULL
  AND c.role IN ('apps', 'all')
  AND sqlc.arg(platform)::text = ANY(c.platforms)
ORDER BY c.is_default DESC, c.created_at, c.id;
