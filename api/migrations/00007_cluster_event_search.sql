-- +goose Up
-- Reverse event lookup is for maintenance and FK cleanup, never a globally ordered read path.
CREATE INDEX events_deployment_non_agent_seq_idx ON events (deployment_id, seq) WHERE deployment_id IS NOT NULL AND producer_type <> 'agent';
CREATE TABLE event_clusters (
    cluster_id UUID NOT NULL,
    seq BIGINT NOT NULL REFERENCES events(seq) ON DELETE CASCADE,
    stream_position BIGINT,
    event_type TEXT NOT NULL,
    PRIMARY KEY (cluster_id, seq)
);
CREATE INDEX event_clusters_event ON event_clusters USING hash(seq);
CREATE INDEX event_clusters_stream ON event_clusters(cluster_id, stream_position);
-- Type is immutable event access metadata; sparse type filters must seek before payload lookup.
CREATE INDEX event_clusters_type_seq ON event_clusters(cluster_id, event_type, seq);
CREATE INDEX event_clusters_type_stream ON event_clusters(cluster_id, event_type, stream_position);
CREATE INDEX event_clusters_published ON event_clusters(cluster_id, seq) WHERE stream_position > 0;
-- +goose StatementBegin
CREATE FUNCTION event_cluster_memberships(e events) RETURNS TABLE(cluster_id UUID) AS $$
    SELECT e.producer_id WHERE e.producer_id IS NOT NULL
    UNION
    SELECT e.subject_id WHERE e.subject_type = 'cluster' AND e.subject_id IS NOT NULL
    UNION
    SELECT b.cluster_id FROM builds b
    WHERE e.subject_type = 'build' AND b.id = e.subject_id AND b.cluster_id IS NOT NULL
    UNION
    SELECT dp.cluster_id FROM deployment_regions dp
    WHERE dp.deployment_id = e.deployment_id AND e.producer_type <> 'agent'
$$ LANGUAGE sql STABLE;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION event_cluster_insert() RETURNS TRIGGER AS $$
BEGIN
    -- Serialize an event's membership snapshot with concurrent assignment changes. Assignment
    -- triggers hold the corresponding entity row through their refresh, and these locks remain
    -- held until the event commits. The subsequent SPI command gets a fresh READ COMMITTED snapshot.
    PERFORM b.id FROM builds b JOIN (
        SELECT DISTINCT subject_id FROM cluster_new_events WHERE subject_type = 'build'
    ) n ON n.subject_id = b.id ORDER BY b.id FOR SHARE OF b;
    PERFORM d.id FROM deployment_requests d JOIN (
        SELECT DISTINCT deployment_id FROM cluster_new_events WHERE producer_type <> 'agent'
    ) n ON n.deployment_id = d.id ORDER BY d.id FOR SHARE OF d;
    INSERT INTO event_clusters(cluster_id, seq, stream_position, event_type)
    SELECT m.cluster_id, e.seq, e.stream_position, e.type
    FROM cluster_new_events e CROSS JOIN LATERAL event_cluster_memberships(e::events) m
    ON CONFLICT (cluster_id, seq) DO NOTHING;
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd
CREATE TRIGGER event_cluster_insert AFTER INSERT ON events
REFERENCING NEW TABLE AS cluster_new_events FOR EACH STATEMENT EXECUTE FUNCTION event_cluster_insert();
-- +goose StatementBegin
CREATE FUNCTION event_cluster_publish() RETURNS TRIGGER AS $$
BEGIN
    -- A point update through the hash key stays proportional to this event's memberships; a bulk
    -- join against a transition table can instead choose to rescan the installation's whole index.
    UPDATE event_clusters SET stream_position = NEW.stream_position WHERE seq = NEW.seq;
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd
CREATE TRIGGER event_cluster_publish AFTER UPDATE OF stream_position ON events
FOR EACH ROW EXECUTE FUNCTION event_cluster_publish();
-- +goose StatementBegin
CREATE FUNCTION refresh_event_cluster_source(subjects UUID[], membership_source TEXT) RETURNS VOID AS $$
DECLARE event_seqs BIGINT[];
BEGIN
    IF COALESCE(cardinality(subjects), 0) = 0 THEN RETURN; END IF;
    IF membership_source = 'build' THEN
        SELECT array_agg(e.seq) INTO event_seqs FROM events e
        WHERE e.subject_type = 'build' AND e.subject_id = ANY(subjects);
    ELSIF membership_source = 'deployment' THEN
        SELECT array_agg(e.seq) INTO event_seqs FROM events e
        WHERE e.deployment_id = ANY(subjects) AND e.producer_type <> 'agent';
    ELSE RAISE EXCEPTION 'unknown event membership source %', membership_source;
    END IF;
    IF event_seqs IS NULL THEN RETURN; END IF;
    -- Refreshes and publication lock event rows in the same order. Recomputing the complete
    -- union preserves direct membership when an overlapping assignment disappears.
    PERFORM e.seq FROM events e WHERE e.seq = ANY(event_seqs) ORDER BY e.seq FOR NO KEY UPDATE;
    WITH desired AS MATERIALIZED (
        SELECT m.cluster_id, e.seq, e.stream_position, e.type AS event_type
        FROM events e CROSS JOIN LATERAL event_cluster_memberships(e) m
        WHERE e.seq = ANY(event_seqs)
    ), removed AS (
        DELETE FROM event_clusters k WHERE k.seq = ANY(event_seqs)
            AND NOT EXISTS (SELECT 1 FROM desired d WHERE d.seq = k.seq AND d.cluster_id = k.cluster_id)
    )
    INSERT INTO event_clusters(cluster_id, seq, stream_position, event_type)
    SELECT cluster_id, seq, stream_position, event_type FROM desired
    ON CONFLICT (cluster_id, seq) DO NOTHING;

END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION event_cluster_builds_changed() RETURNS TRIGGER AS $$
DECLARE subjects UUID[];
BEGIN
    IF TG_OP = 'INSERT' THEN SELECT array_agg(id) INTO subjects FROM cluster_new_builds;
    ELSIF TG_OP = 'DELETE' THEN SELECT array_agg(id) INTO subjects FROM cluster_old_builds;
    ELSE
        SELECT array_agg(n.id) INTO subjects FROM cluster_new_builds n JOIN cluster_old_builds o USING(id)
        WHERE n.cluster_id IS DISTINCT FROM o.cluster_id;
    END IF;
    PERFORM refresh_event_cluster_source(subjects, 'build');
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd
CREATE TRIGGER event_cluster_builds_insert AFTER INSERT ON builds REFERENCING NEW TABLE AS cluster_new_builds
FOR EACH STATEMENT EXECUTE FUNCTION event_cluster_builds_changed();
CREATE TRIGGER event_cluster_builds_update AFTER UPDATE ON builds
REFERENCING OLD TABLE AS cluster_old_builds NEW TABLE AS cluster_new_builds
FOR EACH STATEMENT EXECUTE FUNCTION event_cluster_builds_changed();
CREATE TRIGGER event_cluster_builds_delete AFTER DELETE ON builds REFERENCING OLD TABLE AS cluster_old_builds
FOR EACH STATEMENT EXECUTE FUNCTION event_cluster_builds_changed();
-- +goose StatementBegin
CREATE FUNCTION event_cluster_deployments_changed() RETURNS TRIGGER AS $$
DECLARE subjects UUID[];
BEGIN
    IF TG_TABLE_NAME = 'placements' THEN
        IF TG_OP = 'INSERT' THEN
            SELECT array_agg(DISTINCT subject) INTO subjects FROM cluster_new_relations n
            CROSS JOIN LATERAL unnest(ARRAY[n.deployment_id,n.pending_deployment_id]) AS ids(subject) WHERE subject IS NOT NULL;
        ELSIF TG_OP = 'DELETE' THEN
            SELECT array_agg(DISTINCT subject) INTO subjects FROM cluster_old_relations o
            CROSS JOIN LATERAL unnest(ARRAY[o.deployment_id,o.pending_deployment_id]) AS ids(subject) WHERE subject IS NOT NULL;
        ELSE
            SELECT array_agg(DISTINCT subject) INTO subjects
            FROM cluster_new_relations n JOIN cluster_old_relations o USING(id)
            CROSS JOIN LATERAL unnest(ARRAY[n.deployment_id,n.pending_deployment_id,o.deployment_id,o.pending_deployment_id]) subject
            WHERE subject IS NOT NULL AND
                (n.cluster_id,n.region,n.deployment_id,n.pending_deployment_id,n.desired_deleted)
                IS DISTINCT FROM (o.cluster_id,o.region,o.deployment_id,o.pending_deployment_id,o.desired_deleted);
        END IF;
    ELSE
        IF TG_OP = 'INSERT' THEN SELECT array_agg(DISTINCT deployment_id) INTO subjects FROM cluster_new_relations;
        ELSIF TG_OP = 'DELETE' THEN SELECT array_agg(DISTINCT deployment_id) INTO subjects FROM cluster_old_relations;
        ELSE
            -- A result's membership can change even if its old (deployment,region) key was replaced.
            SELECT array_agg(DISTINCT deployment_id) INTO subjects FROM (
                (SELECT deployment_id,region,cluster_id FROM cluster_new_relations EXCEPT SELECT deployment_id,region,cluster_id FROM cluster_old_relations)
                UNION
                (SELECT deployment_id,region,cluster_id FROM cluster_old_relations EXCEPT SELECT deployment_id,region,cluster_id FROM cluster_new_relations)
            ) changed;
        END IF;
    END IF;
    IF COALESCE(cardinality(subjects), 0) = 0 THEN RETURN NULL; END IF;
    -- Placement/result writers serialize through the same request rows that event insertion reads.
    PERFORM d.id FROM deployment_requests d WHERE d.id = ANY(subjects) ORDER BY d.id FOR NO KEY UPDATE;
    PERFORM refresh_event_cluster_source(subjects, 'deployment');
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd
CREATE TRIGGER event_cluster_placements_insert AFTER INSERT ON placements REFERENCING NEW TABLE AS cluster_new_relations
FOR EACH STATEMENT EXECUTE FUNCTION event_cluster_deployments_changed();
CREATE TRIGGER event_cluster_placements_update AFTER UPDATE ON placements
REFERENCING OLD TABLE AS cluster_old_relations NEW TABLE AS cluster_new_relations
FOR EACH STATEMENT EXECUTE FUNCTION event_cluster_deployments_changed();
CREATE TRIGGER event_cluster_placements_delete AFTER DELETE ON placements REFERENCING OLD TABLE AS cluster_old_relations
FOR EACH STATEMENT EXECUTE FUNCTION event_cluster_deployments_changed();
CREATE TRIGGER event_cluster_results_insert AFTER INSERT ON deployment_region_results REFERENCING NEW TABLE AS cluster_new_relations
FOR EACH STATEMENT EXECUTE FUNCTION event_cluster_deployments_changed();
CREATE TRIGGER event_cluster_results_update AFTER UPDATE ON deployment_region_results
REFERENCING OLD TABLE AS cluster_old_relations NEW TABLE AS cluster_new_relations
FOR EACH STATEMENT EXECUTE FUNCTION event_cluster_deployments_changed();
CREATE TRIGGER event_cluster_results_delete AFTER DELETE ON deployment_region_results REFERENCING OLD TABLE AS cluster_old_relations
FOR EACH STATEMENT EXECUTE FUNCTION event_cluster_deployments_changed();
-- Existing events get the same derived membership as new events.
INSERT INTO event_clusters(cluster_id, seq, stream_position, event_type)
SELECT m.cluster_id,e.seq,e.stream_position,e.type
FROM events e CROSS JOIN LATERAL event_cluster_memberships(e) m;

DROP FUNCTION events_matching(UUID, BOOLEAN, TEXT[], UUID, UUID, UUID[], BOOLEAN, UUID, UUID, TIMESTAMPTZ, TIMESTAMPTZ, BIGINT, BIGINT, TEXT[], TEXT[], TEXT[], TEXT[], TEXT[], TEXT[], TEXT);
-- +goose Down
DROP TRIGGER event_cluster_insert ON events;
DROP TRIGGER event_cluster_publish ON events;
DROP TRIGGER event_cluster_builds_insert ON builds;
DROP TRIGGER event_cluster_builds_update ON builds;
DROP TRIGGER event_cluster_builds_delete ON builds;
DROP TRIGGER event_cluster_placements_insert ON placements;
DROP TRIGGER event_cluster_placements_update ON placements;
DROP TRIGGER event_cluster_placements_delete ON placements;
DROP TRIGGER event_cluster_results_insert ON deployment_region_results;
DROP TRIGGER event_cluster_results_update ON deployment_region_results;
DROP TRIGGER event_cluster_results_delete ON deployment_region_results;
DROP FUNCTION event_cluster_insert();
DROP FUNCTION event_cluster_publish();
DROP FUNCTION event_cluster_builds_changed();
DROP FUNCTION event_cluster_deployments_changed();
DROP FUNCTION refresh_event_cluster_source(UUID[],TEXT);
DROP FUNCTION event_cluster_memberships(events);
DROP TABLE event_clusters;
DROP INDEX events_deployment_non_agent_seq_idx;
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
