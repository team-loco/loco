-- +goose Up
-- Reported by the agent: the one hostname the cluster's object store answers at, or '' for the s3.<region> names.
ALTER TABLE clusters ADD COLUMN object_store_hostname TEXT NOT NULL DEFAULT '';

-- The hostname of the store that holds each bucket, for the buckets whose cluster has one.
CREATE VIEW bucket_hostnames AS
SELECT b.resource_id, b.environment_id, c.object_store_hostname AS hostname
FROM buckets b
JOIN placements p ON p.resource_id = b.resource_id AND p.environment_id = b.environment_id
    AND NOT p.desired_deleted AND p.desired_spec IS NOT NULL
JOIN clusters c ON c.id = p.cluster_id
WHERE c.object_store_hostname <> '';

-- A bucket on a store with its own hostname is reachable whatever app domains its cluster serves.
CREATE OR REPLACE VIEW resource_region_inputs AS
SELECT l.resource_id,
       l.environment_id,
       e.slug AS environment_slug,
       l.region,
       l.cluster_id,
       l.deployment_id,
       l.status AS placement_status,
       l.desired_replicas,
       COALESCE((SELECT r.snapshot->'problem' FROM deployment_regions r WHERE r.deployment_id = l.deployment_id AND r.cluster_id = l.cluster_id), 'null'::jsonb)::jsonb AS problem,
       (p.id IS NOT NULL)::boolean AS placed,
       p.deployment_id AS placed_deployment_id,
       COALESCE(p.ready_replicas, 0)::int AS ready_replicas,
       p.status_updated_at,
       COALESCE(p.region_transition_to, '')::text AS region_transition_to,
       p.region_transition_at,
       COALESCE((SELECT ro.replicas FROM placement_observations ro WHERE ro.placement_id = p.id),
                '[]'::jsonb)::jsonb AS replicas,
       h.last_heartbeat,
       h.health_status,
       -- '' for a service; for a job, paused, failed when its newest finished run failed, or ok
       CASE WHEN r.type = 'job' THEN CASE
           WHEN COALESCE((re.spec->>'paused')::boolean, false) THEN 'paused'
           WHEN (SELECT jr.outcome FROM job_runs jr
                 WHERE jr.resource_id = l.resource_id AND jr.environment_id = l.environment_id
                   AND jr.cluster_id = l.cluster_id AND jr.outcome IN ('succeeded', 'failed', 'timed_out')
                 ORDER BY jr.finished_at DESC, jr.id DESC LIMIT 1) IN ('failed', 'timed_out') THEN 'failed'
           ELSE 'ok' END ELSE '' END::text AS job_state,
       p.job_next_run_at,
       ARRAY(
           SELECT rd.domain FROM resource_domains rd
           WHERE rd.resource_id = l.resource_id
             AND rd.environment_id = l.environment_id
             AND rd.domain_source = 'app'
             AND NOT (rd.app_domain = ANY(c.domains))
             AND NOT (r.type = 'bucket' AND c.object_store_hostname <> '')
           ORDER BY rd.domain
       )::text[] AS unserved_domains
FROM live_regions l
JOIN resources r ON r.id = l.resource_id
JOIN environments e ON e.id = l.environment_id
JOIN clusters c ON c.id = l.cluster_id
LEFT JOIN resource_environments re ON re.resource_id = l.resource_id AND re.environment_id = l.environment_id
LEFT JOIN cluster_heartbeats h ON h.cluster_id = l.cluster_id
LEFT JOIN placements p ON p.resource_id = l.resource_id AND p.environment_id = l.environment_id
    AND p.cluster_id = l.cluster_id AND NOT p.desired_deleted;

-- +goose Down
CREATE OR REPLACE VIEW resource_region_inputs AS
SELECT l.resource_id,
       l.environment_id,
       e.slug AS environment_slug,
       l.region,
       l.cluster_id,
       l.deployment_id,
       l.status AS placement_status,
       l.desired_replicas,
       COALESCE((SELECT r.snapshot->'problem' FROM deployment_regions r WHERE r.deployment_id = l.deployment_id AND r.cluster_id = l.cluster_id), 'null'::jsonb)::jsonb AS problem,
       (p.id IS NOT NULL)::boolean AS placed,
       p.deployment_id AS placed_deployment_id,
       COALESCE(p.ready_replicas, 0)::int AS ready_replicas,
       p.status_updated_at,
       COALESCE(p.region_transition_to, '')::text AS region_transition_to,
       p.region_transition_at,
       COALESCE((SELECT ro.replicas FROM placement_observations ro WHERE ro.placement_id = p.id),
                '[]'::jsonb)::jsonb AS replicas,
       h.last_heartbeat,
       h.health_status,
       -- '' for a service; for a job, paused, failed when its newest finished run failed, or ok
       CASE WHEN r.type = 'job' THEN CASE
           WHEN COALESCE((re.spec->>'paused')::boolean, false) THEN 'paused'
           WHEN (SELECT jr.outcome FROM job_runs jr
                 WHERE jr.resource_id = l.resource_id AND jr.environment_id = l.environment_id
                   AND jr.cluster_id = l.cluster_id AND jr.outcome IN ('succeeded', 'failed', 'timed_out')
                 ORDER BY jr.finished_at DESC, jr.id DESC LIMIT 1) IN ('failed', 'timed_out') THEN 'failed'
           ELSE 'ok' END ELSE '' END::text AS job_state,
       p.job_next_run_at,
       ARRAY(
           SELECT rd.domain FROM resource_domains rd
           WHERE rd.resource_id = l.resource_id
             AND rd.environment_id = l.environment_id
             AND rd.domain_source = 'app'
             AND NOT (rd.app_domain = ANY(c.domains))
           ORDER BY rd.domain
       )::text[] AS unserved_domains
FROM live_regions l
JOIN resources r ON r.id = l.resource_id
JOIN environments e ON e.id = l.environment_id
JOIN clusters c ON c.id = l.cluster_id
LEFT JOIN resource_environments re ON re.resource_id = l.resource_id AND re.environment_id = l.environment_id
LEFT JOIN cluster_heartbeats h ON h.cluster_id = l.cluster_id
LEFT JOIN placements p ON p.resource_id = l.resource_id AND p.environment_id = l.environment_id
    AND p.cluster_id = l.cluster_id AND NOT p.desired_deleted;

DROP VIEW bucket_hostnames;
ALTER TABLE clusters DROP COLUMN object_store_hostname;
