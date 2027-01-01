-- +goose Up
-- Lists and checks for new rows read events and audit records by seq.
DROP FUNCTION events_matching(UUID, BOOLEAN, TEXT[], UUID, UUID, UUID[], BOOLEAN, UUID, UUID, TIMESTAMPTZ, TIMESTAMPTZ, BIGINT, BIGINT, TEXT[], TEXT[], TEXT[], TEXT[], TEXT[], TEXT[], TEXT);
DROP FUNCTION audit_matching(UUID, BOOLEAN, TEXT[], UUID, UUID, UUID, UUID, TEXT, TIMESTAMPTZ, TIMESTAMPTZ, BIGINT, BIGINT, TEXT, UUID);

-- +goose StatementBegin
-- The events a scope and a filter select, for the list, count and facet reads. A NULL argument or an
-- empty array leaves its condition out, except p_resource_ids, where an empty array keeps no event. A deployment's
-- events include those of the build it deploys, which name the build as their subject. A single-SELECT SQL function is
-- inlined into the calling query, so each query is planned with its own values.
CREATE FUNCTION events_matching(
    p_org_id UUID, p_installation_only BOOLEAN, p_types TEXT[], p_workspace_id UUID, p_resource_id UUID,
    p_resource_ids UUID[], p_resources_only BOOLEAN, p_environment_id UUID, p_deployment_id UUID,
    p_start_time TIMESTAMPTZ, p_end_time TIMESTAMPTZ, p_before_seq BIGINT,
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

-- +goose StatementBegin
-- The audit records the filters select. A NULL filter selects every record, an empty actions array every
-- action, and installation_only the records of no organization when org_id is NULL. A single-SELECT SQL
-- function is inlined into the calling query, so each query is planned with its own filter values.
CREATE FUNCTION audit_matching(
    p_org_id UUID, p_installation_only BOOLEAN, p_actions TEXT[], p_workspace_id UUID, p_resource_id UUID,
    p_environment_id UUID, p_actor_id UUID, p_actor_type TEXT, p_start_time TIMESTAMPTZ, p_end_time TIMESTAMPTZ,
    p_before_seq BIGINT, p_request_id TEXT, p_target_id UUID
) RETURNS SETOF audit_log AS $$
    SELECT a.* FROM audit_log a
    WHERE (p_org_id IS NULL OR a.org_id = p_org_id)
        AND (NOT p_installation_only OR a.org_id IS NULL)
        AND (cardinality(p_actions) = 0 OR a.action = ANY(p_actions))
        AND (p_workspace_id IS NULL OR a.workspace_id = p_workspace_id OR a.workspace_id IS NULL)
        AND (p_resource_id IS NULL OR a.resource_id = p_resource_id)
        AND (p_environment_id IS NULL OR a.environment_id = p_environment_id)
        AND (p_actor_id IS NULL OR a.principal_id = p_actor_id)
        AND (p_actor_type IS NULL OR a.principal_type::text = p_actor_type)
        AND (p_start_time IS NULL OR a.occurred_at >= p_start_time)
        AND (p_end_time IS NULL OR a.occurred_at < p_end_time)
        AND (p_before_seq IS NULL OR a.seq < p_before_seq)
        AND (p_request_id IS NULL OR a.request_id = p_request_id)
        AND (p_target_id IS NULL OR a.target_id = p_target_id)
$$ LANGUAGE sql STABLE;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION events_reject_update() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'events are append-only';
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

-- +goose StatementBegin
-- A denied record also counts its repeats: an update may add one to repeat_count and change nothing else.
CREATE OR REPLACE FUNCTION audit_log_reject_update() RETURNS trigger AS $$
DECLARE
    counts_a_repeat BOOLEAN := OLD.outcome = 'denied' AND NEW.repeat_count = OLD.repeat_count + 1;
    only_repeat_count BOOLEAN := (to_jsonb(OLD) - 'repeat_count') = (to_jsonb(NEW) - 'repeat_count');
BEGIN
    IF counts_a_repeat AND only_repeat_count THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'audit records are append-only';
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

-- +goose StatementBegin
-- Deletes up to batch_size audit records past the cutoff with a seq above after_seq, skipping any a foreign
-- key still references (a reference must restrict deletion, never cascade). Returns the last seq it examined and how many records it deleted.
CREATE OR REPLACE FUNCTION audit_log_expire(cutoff TIMESTAMPTZ, after_seq BIGINT, batch_size INT) RETURNS BIGINT[] AS $$
DECLARE
    candidate BIGINT;
    last_seq BIGINT := after_seq;
    deleted BIGINT := 0;
BEGIN
    PERFORM set_config('loco.audit_retention', 'on', true);
    FOR candidate IN
        SELECT a.seq FROM audit_log a WHERE a.occurred_at < cutoff AND a.seq > after_seq ORDER BY a.seq LIMIT batch_size
    LOOP
        last_seq := candidate;
        BEGIN
            DELETE FROM audit_log WHERE audit_log.seq = candidate;
            deleted := deleted + 1;
        EXCEPTION WHEN foreign_key_violation OR restrict_violation THEN
            NULL;
        END;
    END LOOP;
    PERFORM set_config('loco.audit_retention', 'off', true);
    RETURN ARRAY[last_seq, deleted];
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

-- Dropping the columns drops their indexes.
ALTER TABLE events DROP COLUMN stream_position;
ALTER TABLE audit_log DROP COLUMN stream_position;
DROP TABLE event_stream_counter;

-- +goose Down
CREATE TABLE event_stream_counter (
    singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    position BIGINT NOT NULL DEFAULT 0
);
INSERT INTO event_stream_counter DEFAULT VALUES;
ALTER TABLE events ADD COLUMN stream_position BIGINT;
ALTER TABLE audit_log ADD COLUMN stream_position BIGINT;
CREATE INDEX events_unpublished_seq_idx ON events (seq) WHERE stream_position IS NULL;
CREATE UNIQUE INDEX events_stream_position_idx ON events (stream_position);
CREATE INDEX events_org_stream_position_idx ON events (org_id, stream_position) WHERE stream_position IS NOT NULL;
CREATE INDEX events_workspace_stream_position_idx ON events (workspace_id, stream_position) WHERE stream_position IS NOT NULL;
CREATE INDEX events_resource_stream_position_idx ON events (resource_id, stream_position) WHERE stream_position IS NOT NULL;
CREATE INDEX audit_log_unpublished_seq_idx ON audit_log (seq) WHERE stream_position IS NULL;
CREATE UNIQUE INDEX audit_log_stream_position_idx ON audit_log (stream_position);
CREATE INDEX audit_log_org_stream_position_idx ON audit_log (org_id, stream_position);

DROP FUNCTION events_matching(UUID, BOOLEAN, TEXT[], UUID, UUID, UUID[], BOOLEAN, UUID, UUID, TIMESTAMPTZ, TIMESTAMPTZ, BIGINT, TEXT[], TEXT[], TEXT[], TEXT[], TEXT[], TEXT[], TEXT);
DROP FUNCTION audit_matching(UUID, BOOLEAN, TEXT[], UUID, UUID, UUID, UUID, TEXT, TIMESTAMPTZ, TIMESTAMPTZ, BIGINT, TEXT, UUID);

-- +goose StatementBegin
-- The events a scope and a filter select, for the list, stream, count and facet reads. A NULL argument or an
-- empty array leaves its condition out, except p_resource_ids, where an empty array keeps no event. A deployment's
-- events include those of the build it deploys, which name the build as their subject. A single-SELECT SQL function is
-- inlined into the calling query, so each query is planned with its own values.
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

-- +goose StatementBegin
-- The audit records the filters select. A NULL filter selects every record, an empty actions array every
-- action, installation_only the records of no organization when org_id is NULL, and after_position the
-- published records after that stream position. A single-SELECT SQL function is inlined into the calling
-- query, so each query is planned with its own filter values.
CREATE FUNCTION audit_matching(
    p_org_id UUID, p_installation_only BOOLEAN, p_actions TEXT[], p_workspace_id UUID, p_resource_id UUID,
    p_environment_id UUID, p_actor_id UUID, p_actor_type TEXT, p_start_time TIMESTAMPTZ, p_end_time TIMESTAMPTZ,
    p_before_seq BIGINT, p_after_position BIGINT, p_request_id TEXT, p_target_id UUID
) RETURNS SETOF audit_log AS $$
    SELECT a.* FROM audit_log a
    WHERE (p_org_id IS NULL OR a.org_id = p_org_id)
        AND (NOT p_installation_only OR a.org_id IS NULL)
        AND (cardinality(p_actions) = 0 OR a.action = ANY(p_actions))
        AND (p_workspace_id IS NULL OR a.workspace_id = p_workspace_id OR a.workspace_id IS NULL)
        AND (p_resource_id IS NULL OR a.resource_id = p_resource_id)
        AND (p_environment_id IS NULL OR a.environment_id = p_environment_id)
        AND (p_actor_id IS NULL OR a.principal_id = p_actor_id)
        AND (p_actor_type IS NULL OR a.principal_type::text = p_actor_type)
        AND (p_start_time IS NULL OR a.occurred_at >= p_start_time)
        AND (p_end_time IS NULL OR a.occurred_at < p_end_time)
        AND (p_before_seq IS NULL OR a.seq < p_before_seq)
        AND (p_after_position IS NULL OR a.stream_position > p_after_position)
        AND (p_request_id IS NULL OR a.request_id = p_request_id)
        AND (p_target_id IS NULL OR a.target_id = p_target_id)
$$ LANGUAGE sql STABLE;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION events_reject_update() RETURNS trigger AS $$
BEGIN
    IF OLD.stream_position IS NULL AND NEW.stream_position > 0
        AND (to_jsonb(OLD) - 'stream_position') = (to_jsonb(NEW) - 'stream_position') THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'events are append-only';
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

-- +goose StatementBegin
-- A denied record also counts its repeats: an update may add one to repeat_count and change nothing else.
CREATE OR REPLACE FUNCTION audit_log_reject_update() RETURNS trigger AS $$
DECLARE
    counts_a_repeat BOOLEAN := OLD.outcome = 'denied' AND NEW.repeat_count = OLD.repeat_count + 1;
    only_repeat_count BOOLEAN := (to_jsonb(OLD) - 'repeat_count') = (to_jsonb(NEW) - 'repeat_count');
    publishes BOOLEAN := OLD.stream_position IS NULL AND NEW.stream_position > 0;
    only_stream_position BOOLEAN := (to_jsonb(OLD) - 'stream_position') = (to_jsonb(NEW) - 'stream_position');
BEGIN
    IF counts_a_repeat AND only_repeat_count THEN
        RETURN NEW;
    END IF;
    IF publishes AND only_stream_position THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'audit records are append-only';
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

-- +goose StatementBegin
-- Deletes up to batch_size audit records past the cutoff with a seq above after_seq, skipping any a foreign
-- key still references (a reference must restrict deletion, never cascade). Returns the last seq it examined and how many records it deleted.
CREATE OR REPLACE FUNCTION audit_log_expire(cutoff TIMESTAMPTZ, after_seq BIGINT, batch_size INT) RETURNS BIGINT[] AS $$
DECLARE
    candidate BIGINT;
    last_seq BIGINT := after_seq;
    deleted BIGINT := 0;
BEGIN
    PERFORM set_config('loco.audit_retention', 'on', true);
    FOR candidate IN
        SELECT a.seq FROM audit_log a WHERE a.occurred_at < cutoff AND a.stream_position IS NOT NULL AND a.seq > after_seq ORDER BY a.seq LIMIT batch_size
    LOOP
        last_seq := candidate;
        BEGIN
            DELETE FROM audit_log WHERE audit_log.seq = candidate;
            deleted := deleted + 1;
        EXCEPTION WHEN foreign_key_violation OR restrict_violation THEN
            NULL;
        END;
    END LOOP;
    PERFORM set_config('loco.audit_retention', 'off', true);
    RETURN ARRAY[last_seq, deleted];
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd
