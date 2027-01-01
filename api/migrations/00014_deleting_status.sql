-- +goose Up
-- What a region's status is derived from. deleting is whether the volume's disk waits to be deleted.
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
       )::text[] AS unserved_domains,
       COALESCE(re.volume_delete_after IS NOT NULL, false) AS deleting
FROM live_regions l
JOIN resources r ON r.id = l.resource_id
JOIN environments e ON e.id = l.environment_id
JOIN clusters c ON c.id = l.cluster_id
LEFT JOIN resource_environments re ON re.resource_id = l.resource_id AND re.environment_id = l.environment_id
LEFT JOIN cluster_heartbeats h ON h.cluster_id = l.cluster_id
LEFT JOIN placements p ON p.resource_id = l.resource_id AND p.environment_id = l.environment_id
    AND p.cluster_id = l.cluster_id AND NOT p.desired_deleted;

-- +goose StatementBegin
-- An environment's status from its regions' statuses; NULL for no statuses or one that is not a region status.
CREATE OR REPLACE FUNCTION environment_status (statuses TEXT[]) RETURNS TEXT LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE
        WHEN cardinality(statuses) = 0 OR NOT statuses <@ ARRAY[
            'RESOURCE_STATUS_HEALTHY', 'RESOURCE_STATUS_DEGRADED', 'RESOURCE_STATUS_UNAVAILABLE',
            'RESOURCE_STATUS_DEPLOYING', 'RESOURCE_STATUS_UNKNOWN', 'RESOURCE_STATUS_PAUSED',
            'RESOURCE_STATUS_DELETING'] THEN NULL
        WHEN statuses[1] = ALL(statuses) THEN statuses[1]
        WHEN statuses && ARRAY['RESOURCE_STATUS_UNAVAILABLE', 'RESOURCE_STATUS_DEGRADED'] THEN 'RESOURCE_STATUS_DEGRADED'
        WHEN 'RESOURCE_STATUS_UNKNOWN' = ANY(statuses) THEN 'RESOURCE_STATUS_UNKNOWN'
        WHEN statuses <@ ARRAY['RESOURCE_STATUS_HEALTHY', 'RESOURCE_STATUS_PAUSED'] THEN 'RESOURCE_STATUS_PAUSED'
        ELSE 'RESOURCE_STATUS_DEPLOYING'
    END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- An environment's status from its regions' statuses; NULL for no statuses or one that is not a region status.
CREATE OR REPLACE FUNCTION environment_status (statuses TEXT[]) RETURNS TEXT LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE
        WHEN cardinality(statuses) = 0 OR NOT statuses <@ ARRAY[
            'RESOURCE_STATUS_HEALTHY', 'RESOURCE_STATUS_DEGRADED', 'RESOURCE_STATUS_UNAVAILABLE',
            'RESOURCE_STATUS_DEPLOYING', 'RESOURCE_STATUS_UNKNOWN', 'RESOURCE_STATUS_PAUSED'] THEN NULL
        WHEN statuses[1] = ALL(statuses) THEN statuses[1]
        WHEN statuses && ARRAY['RESOURCE_STATUS_UNAVAILABLE', 'RESOURCE_STATUS_DEGRADED'] THEN 'RESOURCE_STATUS_DEGRADED'
        WHEN 'RESOURCE_STATUS_UNKNOWN' = ANY(statuses) THEN 'RESOURCE_STATUS_UNKNOWN'
        WHEN statuses <@ ARRAY['RESOURCE_STATUS_HEALTHY', 'RESOURCE_STATUS_PAUSED'] THEN 'RESOURCE_STATUS_PAUSED'
        ELSE 'RESOURCE_STATUS_DEPLOYING'
    END
$$;
-- +goose StatementEnd

DROP VIEW resource_region_inputs;
CREATE VIEW resource_region_inputs AS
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
