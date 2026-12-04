-- +goose Up
CREATE INDEX events_producer_seq_idx ON events (producer_id, seq DESC) WHERE producer_id IS NOT NULL;
DROP FUNCTION events_matching(UUID, BOOLEAN, TEXT[], UUID, UUID, UUID[], BOOLEAN, UUID, UUID, TIMESTAMPTZ, TIMESTAMPTZ, BIGINT, BIGINT, TEXT[], TEXT[], TEXT[], TEXT[], TEXT[], TEXT[], TEXT);
-- +goose StatementBegin
CREATE FUNCTION events_matching(
    p_org_id UUID, p_installation_only BOOLEAN, p_types TEXT[], p_workspace_id UUID, p_resource_id UUID,
    p_resource_ids UUID[], p_resources_only BOOLEAN, p_environment_id UUID, p_deployment_id UUID,
    p_start_time TIMESTAMPTZ, p_end_time TIMESTAMPTZ, p_after_position BIGINT, p_before_seq BIGINT,
    p_filter_types TEXT[], p_severities TEXT[], p_regions TEXT[], p_reasons TEXT[], p_producers TEXT[],
    p_resources TEXT[], p_request_id TEXT, p_query TEXT, p_cluster_id UUID
) RETURNS SETOF events AS $$
    SELECT e.* FROM events e
    WHERE (p_org_id IS NULL OR e.org_id = p_org_id)
        AND (NOT p_installation_only OR e.org_id IS NULL)
        AND (COALESCE(cardinality(p_types), 0) = 0 OR e.type = ANY(p_types))
        AND (p_workspace_id IS NULL OR e.workspace_id = p_workspace_id)
        AND (p_resource_id IS NULL OR e.resource_id = p_resource_id)
        AND (p_resource_ids IS NULL OR e.resource_id = ANY(p_resource_ids))
        AND (NOT p_resources_only OR EXISTS (
            SELECT 1 FROM resources r WHERE r.id = e.resource_id AND r.workspace_id = e.workspace_id))
        AND (p_environment_id IS NULL OR e.environment_id = p_environment_id)
        AND (p_deployment_id IS NULL OR (e.deployment_id = p_deployment_id OR (e.subject_type = 'build'
            AND e.subject_id = (SELECT d.build_id FROM deployments d WHERE d.id = p_deployment_id))))
        AND (p_start_time IS NULL OR e.occurred_at >= p_start_time)
        AND (p_end_time IS NULL OR e.occurred_at < p_end_time)
        AND (p_after_position IS NULL OR e.stream_position > p_after_position)
        AND (p_before_seq IS NULL OR e.seq < p_before_seq)
        AND (COALESCE(cardinality(p_filter_types), 0) = 0 OR e.type = ANY(p_filter_types))
        AND (COALESCE(cardinality(p_severities), 0) = 0 OR event_severity(e.type, e.data) = ANY(p_severities))
        AND (COALESCE(cardinality(p_regions), 0) = 0 OR event_region(e.data) = ANY(p_regions))
        AND (COALESCE(cardinality(p_reasons), 0) = 0 OR e.reason = ANY(p_reasons))
        AND (COALESCE(cardinality(p_producers), 0) = 0 OR e.producer_type::text = ANY(p_producers))
        AND (COALESCE(cardinality(p_resources), 0) = 0 OR EXISTS (
            SELECT 1 FROM resources r WHERE r.id = e.resource_id
                AND (r.name = ANY(p_resources) OR r.slug = ANY(p_resources))))
        AND (p_request_id IS NULL OR e.request_id = p_request_id)
        AND (p_cluster_id IS NULL OR
            (e.subject_type = 'cluster' AND e.subject_id = p_cluster_id)
            OR e.producer_id = p_cluster_id
            OR EXISTS (SELECT 1 FROM deployment_regions dp
                WHERE dp.deployment_id = e.deployment_id AND dp.cluster_id = p_cluster_id
                    AND (e.producer_type <> 'agent' OR e.producer_id = p_cluster_id))
            OR EXISTS (SELECT 1 FROM builds b
                WHERE e.subject_type = 'build' AND b.id = e.subject_id AND b.cluster_id = p_cluster_id))
        AND (p_query = '' OR position(lower(p_query) IN lower(concat_ws(' ',
            event_title(e.type, e.data), e.type, e.message, e.reason, e.data::text))) > 0
            OR EXISTS (SELECT 1 FROM resources r WHERE r.id = e.resource_id
                AND position(lower(p_query) IN lower(concat_ws(' ', r.name, r.slug))) > 0))
$$ LANGUAGE sql STABLE;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION events_matching(UUID, BOOLEAN, TEXT[], UUID, UUID, UUID[], BOOLEAN, UUID, UUID, TIMESTAMPTZ, TIMESTAMPTZ, BIGINT, BIGINT, TEXT[], TEXT[], TEXT[], TEXT[], TEXT[], TEXT[], TEXT, TEXT, UUID);
DROP INDEX events_producer_seq_idx;
-- +goose StatementBegin
CREATE FUNCTION events_matching(
    p_org_id UUID, p_installation_only BOOLEAN, p_types TEXT[], p_workspace_id UUID, p_resource_id UUID,
    p_resource_ids UUID[], p_resources_only BOOLEAN, p_environment_id UUID, p_deployment_id UUID,
    p_start_time TIMESTAMPTZ, p_end_time TIMESTAMPTZ, p_after_position BIGINT, p_before_seq BIGINT,
    p_filter_types TEXT[], p_severities TEXT[], p_regions TEXT[], p_reasons TEXT[], p_producers TEXT[],
    p_resources TEXT[], p_request_id TEXT
) RETURNS SETOF events AS $$
    SELECT e.* FROM events e
    WHERE (p_org_id IS NULL OR e.org_id = p_org_id)
        AND (NOT p_installation_only OR e.org_id IS NULL)
        AND (COALESCE(cardinality(p_types), 0) = 0 OR e.type = ANY(p_types))
        AND (p_workspace_id IS NULL OR e.workspace_id = p_workspace_id)
        AND (p_resource_id IS NULL OR e.resource_id = p_resource_id)
        AND (p_resource_ids IS NULL OR e.resource_id = ANY(p_resource_ids))
        AND (NOT p_resources_only OR EXISTS (
            SELECT 1 FROM resources r WHERE r.id = e.resource_id AND r.workspace_id = e.workspace_id))
        AND (p_environment_id IS NULL OR e.environment_id = p_environment_id)
        AND (p_deployment_id IS NULL OR (e.deployment_id = p_deployment_id OR (e.subject_type = 'build'
            AND e.subject_id = (SELECT d.build_id FROM deployments d WHERE d.id = p_deployment_id))))
        AND (p_start_time IS NULL OR e.occurred_at >= p_start_time)
        AND (p_end_time IS NULL OR e.occurred_at < p_end_time)
        AND (p_after_position IS NULL OR e.stream_position > p_after_position)
        AND (p_before_seq IS NULL OR e.seq < p_before_seq)
        AND (COALESCE(cardinality(p_filter_types), 0) = 0 OR e.type = ANY(p_filter_types))
        AND (COALESCE(cardinality(p_severities), 0) = 0 OR event_severity(e.type, e.data) = ANY(p_severities))
        AND (COALESCE(cardinality(p_regions), 0) = 0 OR event_region(e.data) = ANY(p_regions))
        AND (COALESCE(cardinality(p_reasons), 0) = 0 OR e.reason = ANY(p_reasons))
        AND (COALESCE(cardinality(p_producers), 0) = 0 OR e.producer_type::text = ANY(p_producers))
        AND (COALESCE(cardinality(p_resources), 0) = 0 OR EXISTS (
            SELECT 1 FROM resources r WHERE r.id = e.resource_id
                AND (r.name = ANY(p_resources) OR r.slug = ANY(p_resources))))
        AND (p_request_id IS NULL OR e.request_id = p_request_id)
$$ LANGUAGE sql STABLE;
-- +goose StatementEnd
