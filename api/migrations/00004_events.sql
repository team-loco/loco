-- +goose Up
-- Events and audit records draw seq from one sequence, so the publisher orders both by it.
CREATE SEQUENCE record_seq;

CREATE TYPE producer_type AS ENUM ('agent', 'controller', 'builder', 'api', 'scheduler');

-- What a component observed. An event names the component that reported it, never a person.
CREATE TABLE events (
    seq BIGINT PRIMARY KEY DEFAULT nextval('record_seq'),
    stream_position BIGINT,
    id UUID NOT NULL UNIQUE DEFAULT uuidv7(),
    type TEXT NOT NULL,
    org_id UUID,
    workspace_id UUID,
    resource_id UUID,
    environment_id UUID,
    deployment_id UUID,
    producer_type producer_type NOT NULL,
    -- The producer's ID: the cluster of an agent, a builder or a controller.
    producer_id UUID,
    subject_type TEXT,
    subject_id UUID,
    -- A machine-readable cause, such as crash_loop, and the producer's own diagnostic text.
    reason TEXT NOT NULL DEFAULT '',
    message TEXT NOT NULL DEFAULT '',
    request_id TEXT,
    traceparent TEXT,
    data JSONB NOT NULL DEFAULT '{}',
    -- When the producer observed it, and when the API stored it.
    occurred_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX events_org_request_idx ON events (org_id, request_id);

CREATE INDEX events_org_type_seq_idx ON events (org_id, type, seq DESC);
CREATE INDEX events_workspace_type_seq_idx ON events (workspace_id, type, seq DESC);
CREATE INDEX events_org_environment_seq_idx ON events (org_id, environment_id, seq DESC);

CREATE INDEX events_workspace_seq_idx ON events (workspace_id, seq DESC);
CREATE INDEX events_resource_seq_idx ON events (resource_id, seq DESC);
CREATE INDEX events_org_seq_idx ON events (org_id, seq DESC);
CREATE INDEX events_recorded_at_idx ON events (recorded_at);
CREATE INDEX events_occurred_at_idx ON events (occurred_at);
CREATE INDEX events_unpublished_seq_idx ON events (seq) WHERE stream_position IS NULL;
CREATE UNIQUE INDEX events_stream_position_idx ON events (stream_position);
CREATE INDEX events_org_stream_position_idx ON events (org_id, stream_position) WHERE stream_position IS NOT NULL;
CREATE INDEX events_workspace_stream_position_idx ON events (workspace_id, stream_position) WHERE stream_position IS NOT NULL;
CREATE INDEX events_resource_stream_position_idx ON events (resource_id, stream_position) WHERE stream_position IS NOT NULL;
CREATE INDEX events_subject_seq_idx ON events (subject_type, subject_id, seq DESC) WHERE subject_id IS NOT NULL;
CREATE INDEX events_deployment_seq_idx ON events (deployment_id, seq DESC) WHERE deployment_id IS NOT NULL;
-- Functional dependencies between an event's organization, workspace, environment and resource.
CREATE STATISTICS events_scope_stats (dependencies) ON org_id, workspace_id, environment_id, resource_id FROM events;

CREATE TABLE event_stream_counter (
    singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    position BIGINT NOT NULL DEFAULT 0
);
INSERT INTO event_stream_counter DEFAULT VALUES;

-- +goose StatementBegin
CREATE FUNCTION events_reject_update() RETURNS trigger AS $$
BEGIN
    IF OLD.stream_position IS NULL AND NEW.stream_position > 0
        AND (to_jsonb(OLD) - 'stream_position') = (to_jsonb(NEW) - 'stream_position') THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'events are append-only';
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER events_append_only
BEFORE UPDATE ON events
FOR EACH ROW EXECUTE FUNCTION events_reject_update();

CREATE TYPE audit_outcome AS ENUM ('succeeded', 'denied', 'failed');
CREATE TYPE principal_type AS ENUM ('user', 'api_token', 'system');
CREATE TYPE credential_type AS ENUM ('session', 'cli_session', 'api_token', 'none');

-- Who did what. Identity, credential and target name are snapshots taken at write time, so the table
-- has no foreign key to users, tokens, workspaces or organizations.
CREATE TABLE audit_log (
    seq BIGINT PRIMARY KEY DEFAULT nextval('record_seq'),
    stream_position BIGINT,
    id UUID NOT NULL UNIQUE DEFAULT uuidv7(),
    action TEXT NOT NULL,
    outcome audit_outcome NOT NULL DEFAULT 'succeeded',
    outcome_reason TEXT,
    repeat_count INT NOT NULL DEFAULT 1,
    org_id UUID,
    workspace_id UUID,
    resource_id UUID,
    environment_id UUID,
    target_type TEXT,
    target_id UUID,
    target_name TEXT NOT NULL DEFAULT '',
    principal_type principal_type NOT NULL,
    principal_id UUID,
    principal_name TEXT NOT NULL DEFAULT '',
    principal_email TEXT NOT NULL DEFAULT '',
    credential_type credential_type NOT NULL,
    credential_id UUID,
    credential_name TEXT NOT NULL DEFAULT '',
    token_owner_type entity_type,
    token_owner_id UUID,
    -- The principal used installation authority in org_id, holding no role in it.
    acted_as_operator BOOLEAN NOT NULL DEFAULT false,
    client_ip INET,
    user_agent TEXT NOT NULL DEFAULT '',
    request_id TEXT,
    traceparent TEXT,
    -- Each changed field's before and after, secret fields masked.
    changes JSONB NOT NULL DEFAULT '{}',
    data JSONB NOT NULL DEFAULT '{}',
    occurred_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT audit_log_principal CHECK ((principal_id IS NULL) = (principal_type = 'system')),
    CONSTRAINT audit_log_credential CHECK ((credential_type = 'none') = (principal_type = 'system')),
    CONSTRAINT audit_log_token_owner CHECK (
        ((token_owner_type IS NOT NULL) = (principal_type = 'api_token'))
        AND ((token_owner_id IS NOT NULL) = (principal_type = 'api_token'))
    ),
    CONSTRAINT audit_log_repeats CHECK (repeat_count >= 1 AND (repeat_count = 1 OR outcome = 'denied'))
);

CREATE INDEX audit_log_org_seq_idx ON audit_log (org_id, seq DESC);
CREATE INDEX audit_log_workspace_seq_idx ON audit_log (workspace_id, seq DESC) WHERE workspace_id IS NOT NULL;
CREATE INDEX audit_log_org_level_seq_idx ON audit_log (org_id, seq DESC) WHERE workspace_id IS NULL;
CREATE INDEX audit_log_resource_seq_idx ON audit_log (resource_id, seq DESC) WHERE resource_id IS NOT NULL;
CREATE INDEX audit_log_org_action_seq_idx ON audit_log (org_id, action, seq DESC);
CREATE INDEX audit_log_org_principal_seq_idx ON audit_log (org_id, principal_id, seq DESC);
CREATE INDEX audit_log_principal_seq_idx ON audit_log (principal_id, seq DESC) WHERE principal_id IS NOT NULL;
CREATE INDEX audit_log_org_environment_seq_idx ON audit_log (org_id, environment_id, seq DESC);
CREATE INDEX audit_log_org_request_idx ON audit_log (org_id, request_id);
CREATE INDEX audit_log_target_seq_idx ON audit_log (target_type, target_id, seq DESC) WHERE target_id IS NOT NULL;
CREATE INDEX audit_log_occurred_at_idx ON audit_log (occurred_at);
CREATE INDEX audit_log_unpublished_seq_idx ON audit_log (seq) WHERE stream_position IS NULL;
CREATE UNIQUE INDEX audit_log_stream_position_idx ON audit_log (stream_position);
CREATE INDEX audit_log_org_stream_position_idx ON audit_log (org_id, stream_position);

CREATE INDEX audit_log_denied_idx ON audit_log (principal_id, action, occurred_at DESC) WHERE outcome = 'denied';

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
-- A denied record also counts its repeats: an update may add one to repeat_count and change nothing else.
CREATE FUNCTION audit_log_reject_update() RETURNS trigger AS $$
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

CREATE TRIGGER audit_log_append_only
BEFORE UPDATE ON audit_log
FOR EACH ROW EXECUTE FUNCTION audit_log_reject_update();

-- +goose StatementBegin
-- Only the audit retention job deletes audit records; it sets loco.audit_retention for its transaction.
CREATE FUNCTION audit_log_reject_delete() RETURNS trigger AS $$
BEGIN
    IF current_setting('loco.audit_retention', true) = 'on' THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'audit records are append-only';
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER audit_log_retention_only
BEFORE DELETE ON audit_log
FOR EACH ROW EXECUTE FUNCTION audit_log_reject_delete();

-- +goose StatementBegin
-- Deletes up to batch_size audit records past the cutoff with a seq above after_seq, skipping any a foreign
-- key still references (a reference must restrict deletion, never cascade). Returns the last seq it examined and how many records it deleted.
CREATE FUNCTION audit_log_expire(cutoff TIMESTAMPTZ, after_seq BIGINT, batch_size INT) RETURNS BIGINT[] AS $$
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

-- Builds, deployments and secrets name the audit record that requested, canceled, created or updated
-- them. A restricting reference keeps that record through audit retention.
ALTER TABLE builds
    ADD CONSTRAINT builds_requested_by_audit_fk FOREIGN KEY (requested_by_audit_id)
        REFERENCES audit_log (id) ON DELETE RESTRICT DEFERRABLE INITIALLY DEFERRED,
    ADD CONSTRAINT builds_canceled_by_audit_fk FOREIGN KEY (canceled_by_audit_id)
        REFERENCES audit_log (id) ON DELETE RESTRICT DEFERRABLE INITIALLY DEFERRED;
CREATE INDEX builds_requested_by_audit_idx ON builds (requested_by_audit_id);
CREATE INDEX builds_canceled_by_audit_idx ON builds (canceled_by_audit_id) WHERE canceled_by_audit_id IS NOT NULL;

ALTER TABLE deployment_requests
    ADD CONSTRAINT deployments_requested_by_audit_fk FOREIGN KEY (requested_by_audit_id)
        REFERENCES audit_log (id) ON DELETE RESTRICT DEFERRABLE INITIALLY DEFERRED,
    ADD CONSTRAINT deployments_canceled_by_audit_fk FOREIGN KEY (canceled_by_audit_id)
        REFERENCES audit_log (id) ON DELETE RESTRICT DEFERRABLE INITIALLY DEFERRED;
CREATE INDEX deployments_requested_by_audit_idx ON deployment_requests (requested_by_audit_id);
CREATE INDEX deployments_canceled_by_audit_idx ON deployment_requests (canceled_by_audit_id) WHERE canceled_by_audit_id IS NOT NULL;

ALTER TABLE resource_environments
    ADD CONSTRAINT resource_environments_job_paused_audit_fk FOREIGN KEY (job_paused_audit_id)
        REFERENCES audit_log (id) ON DELETE RESTRICT DEFERRABLE INITIALLY DEFERRED;
CREATE INDEX resource_environments_job_paused_audit_idx ON resource_environments (job_paused_audit_id)
WHERE job_paused_audit_id IS NOT NULL;

ALTER TABLE secrets
    ADD CONSTRAINT secrets_created_by_audit_fk FOREIGN KEY (created_by_audit_id)
        REFERENCES audit_log (id) ON DELETE RESTRICT DEFERRABLE INITIALLY DEFERRED,
    ADD CONSTRAINT secrets_updated_by_audit_fk FOREIGN KEY (updated_by_audit_id)
        REFERENCES audit_log (id) ON DELETE RESTRICT DEFERRABLE INITIALLY DEFERRED;
CREATE INDEX secrets_created_by_audit_idx ON secrets (created_by_audit_id);
CREATE INDEX secrets_updated_by_audit_idx ON secrets (updated_by_audit_id);

-- The principal each audit record names, as loco.audit.v1.PrincipalSnapshot JSON, with the user's
-- current picture. Build, deployment and event reads join it; audit record reads do not.
CREATE VIEW audit_principals AS
SELECT a.id, jsonb_build_object(
    'type', a.principal_type::text,
    'id', COALESCE(a.principal_id::text, ''),
    'name', a.principal_name,
    'email', a.principal_email,
    'credentialType', a.credential_type::text,
    'credentialName', a.credential_name,
    'avatarUrl', COALESCE(u.avatar_url, '')
) AS principal
FROM audit_log a
LEFT JOIN users u ON a.principal_type = 'user' AND u.id = a.principal_id;

CREATE TYPE webhook_kind AS ENUM ('workspace', 'install');

CREATE TABLE webhooks (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    kind webhook_kind NOT NULL,
    workspace_id UUID REFERENCES workspaces(id) ON DELETE CASCADE,
    name TEXT NOT NULL DEFAULT '' CHECK (char_length(name) <= 100),
    url TEXT NOT NULL,
    -- The webhook's data key, wrapped by the secret key provider.
    provider TEXT NOT NULL,
    kek_id TEXT NOT NULL,
    wrapped_dek BYTEA NOT NULL,
    -- The signing secret: an AES-256-GCM nonce followed by the ciphertext under the data key.
    secret BYTEA NOT NULL,
    -- The secret a rotation replaced, sealed the same way; deliveries are also signed with it until it expires.
    previous_secret BYTEA,
    previous_secret_expires_at TIMESTAMPTZ,
    event_types TEXT[] NOT NULL DEFAULT '{}',
    created_by UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT webhooks_previous_secret CHECK ((previous_secret IS NULL) = (previous_secret_expires_at IS NULL)),
    CONSTRAINT webhooks_kind_owner CHECK (
        (kind = 'workspace' AND workspace_id IS NOT NULL)
        OR (kind = 'install' AND workspace_id IS NULL)
    )
);

CREATE INDEX webhooks_created_by_idx ON webhooks (created_by);
CREATE INDEX webhooks_workspace_idx ON webhooks (workspace_id);
CREATE UNIQUE INDEX webhooks_install_url_idx ON webhooks (url) WHERE kind = 'install';

CREATE TABLE webhook_deliveries (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    webhook_id UUID NOT NULL REFERENCES webhooks(id) ON DELETE CASCADE,
    -- Delivery rows have their own retention; deleting an event or audit record leaves them.
    event_seq BIGINT,
    audit_seq BIGINT,
    -- The record's type or action and id, kept so history reads without the record.
    record_type TEXT NOT NULL,
    record_id UUID NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'succeeded', 'failed')),
    attempts INT NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_error TEXT,
    -- The HTTP status the receiver answered the last attempt with; 0 when it gave no response.
    last_status_code INT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    delivered_at TIMESTAMPTZ,
    UNIQUE (webhook_id, event_seq),
    UNIQUE (webhook_id, audit_seq),
    CONSTRAINT webhook_deliveries_record CHECK (num_nonnulls(event_seq, audit_seq) = 1)
);

CREATE VIEW webhook_delivery_results AS
SELECT d.*, (status = 'failed' OR (status = 'pending' AND COALESCE(last_error, '') <> '')) AS failing
FROM webhook_deliveries d;

CREATE INDEX webhook_deliveries_created_at_idx ON webhook_deliveries (created_at);
CREATE INDEX webhook_deliveries_webhook_idx ON webhook_deliveries (webhook_id, created_at DESC, id DESC);
CREATE INDEX webhook_deliveries_webhook_status_idx ON webhook_deliveries (webhook_id, status, created_at DESC, id DESC);

-- +goose StatementBegin
-- Queues the River job that sends a delivery whenever it becomes pending, as webhooks.Args and webhooks.Queue.
CREATE FUNCTION webhook_deliveries_enqueue() RETURNS trigger AS $$
BEGIN
    INSERT INTO river_job (kind, args, queue, max_attempts)
    VALUES ('webhook_delivery', jsonb_build_object('delivery_id', NEW.id), 'webhooks', 32767);
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER webhook_deliveries_enqueue_insert
AFTER INSERT ON webhook_deliveries
FOR EACH ROW EXECUTE FUNCTION webhook_deliveries_enqueue();

CREATE TRIGGER webhook_deliveries_enqueue_requeue
AFTER UPDATE OF status ON webhook_deliveries
FOR EACH ROW WHEN (NEW.status = 'pending' AND OLD.status <> 'pending')
EXECUTE FUNCTION webhook_deliveries_enqueue();

-- +goose StatementBegin
CREATE FUNCTION events_enqueue_webhooks() RETURNS trigger AS $$
BEGIN
    INSERT INTO webhook_deliveries (webhook_id, event_seq, record_type, record_id)
    SELECT w.id, NEW.seq, NEW.type, NEW.id
    FROM webhooks w
    WHERE (w.kind = 'install' OR (w.kind = 'workspace' AND w.workspace_id = NEW.workspace_id))
        AND (cardinality(w.event_types) = 0 OR NEW.type = ANY(w.event_types));
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER events_enqueue_webhooks_insert
AFTER INSERT ON events
FOR EACH ROW EXECUTE FUNCTION events_enqueue_webhooks();

-- +goose StatementBegin
CREATE FUNCTION audit_log_enqueue_webhooks() RETURNS trigger AS $$
BEGIN
    -- A test record goes only to the webhook it tests, whatever that webhook subscribes to.
    INSERT INTO webhook_deliveries (webhook_id, audit_seq, record_type, record_id)
    SELECT w.id, NEW.seq, NEW.action, NEW.id
    FROM webhooks w
    WHERE NEW.outcome = 'succeeded' AND CASE
        WHEN NEW.action = 'webhook.test' THEN w.id = NEW.target_id
        ELSE (w.kind = 'install' OR (w.kind = 'workspace' AND w.workspace_id = NEW.workspace_id))
            AND (cardinality(w.event_types) = 0 OR NEW.action = ANY(w.event_types))
    END;
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER audit_log_enqueue_webhooks_insert
AFTER INSERT ON audit_log
FOR EACH ROW EXECUTE FUNCTION audit_log_enqueue_webhooks();

-- Installation alerts whose condition holds or has not been gone long enough to resolve, one row per label set.
CREATE TABLE alerts (
    fingerprint TEXT PRIMARY KEY,
    id UUID NOT NULL UNIQUE DEFAULT uuidv7(),
    labels JSONB NOT NULL,
    value DOUBLE PRECISION NOT NULL,
    summary TEXT NOT NULL,
    -- When the condition started holding, when the alert fired, and since when a firing alert's condition is gone.
    active_at TIMESTAMPTZ NOT NULL,
    fired_at TIMESTAMPTZ,
    absent_since TIMESTAMPTZ
);

-- +goose StatementBegin
-- The region an event names: its region, or its regions joined.
CREATE FUNCTION event_region (data JSONB) RETURNS TEXT LANGUAGE sql IMMUTABLE AS $$
  SELECT COALESCE(NULLIF(data->>'region', ''), array_to_string(ARRAY(SELECT jsonb_array_elements_text(
    CASE WHEN jsonb_typeof(data->'regions') = 'array' THEN data->'regions' END)), ', '), '')
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- How the dashboard's Events view grades an event; a firing alert by its severity label.
CREATE FUNCTION event_severity (type TEXT, data JSONB) RETURNS TEXT LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE
    WHEN type IN ('build.failed', 'deployment.failed', 'deployment.crashed', 'job.run.failed') THEN 'error'
    WHEN type = 'alert.firing' AND data->'labels'->>'severity' = 'critical' THEN 'error'
    WHEN type IN ('resource.degraded', 'job.run.missed', 'alert.firing') THEN 'warning'
    ELSE 'normal'
  END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The label the dashboard shows for an event; types without one show the type.
CREATE FUNCTION event_title (type TEXT, data JSONB) RETURNS TEXT LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE type
      WHEN 'resource.degraded' THEN 'Degraded'
      WHEN 'resource.recovered' THEN 'Recovered'
      WHEN 'resource.restarted' THEN 'Restarted'
      WHEN 'resource.scaled' THEN 'Scaled'
      WHEN 'resource.deleted' THEN 'Deleted'
      WHEN 'deployment.created' THEN 'Deploy created'
      WHEN 'deployment.ready' THEN 'Deploy ready'
      WHEN 'deployment.failed' THEN 'Deploy failed'
      WHEN 'deployment.crashed' THEN 'Deploy crashed'
      WHEN 'deployment.canceled' THEN 'Deploy canceled'
      WHEN 'build.created' THEN 'Build queued'
      WHEN 'build.started' THEN 'Build started'
      WHEN 'build.succeeded' THEN 'Build succeeded'
      WHEN 'build.failed' THEN 'Build failed'
      WHEN 'build.canceled' THEN 'Build canceled'
      WHEN 'job.run.failed' THEN 'Job run failed'
      WHEN 'job.run.missed' THEN 'Job run missed'
      WHEN 'cluster.silent' THEN 'Cluster silent'
      WHEN 'cluster.recovered' THEN 'Cluster recovered'
      WHEN 'cluster.health_changed' THEN 'Cluster health changed'
      WHEN 'alert.firing' THEN 'Alert firing'
      WHEN 'alert.resolved' THEN 'Alert resolved'
      ELSE type
    END
    || CASE
      WHEN type IN ('resource.degraded', 'resource.recovered', 'resource.restarted',
                    'deployment.ready', 'deployment.failed', 'deployment.crashed',
                    'job.run.failed', 'job.run.missed')
        AND event_region(data) <> '' THEN ' in ' || event_region(data)
      ELSE ''
    END
$$;
-- +goose StatementEnd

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

-- +goose Down
DROP TABLE IF EXISTS alerts;
DROP VIEW IF EXISTS webhook_delivery_results;
DROP TABLE IF EXISTS webhook_deliveries;
DROP FUNCTION IF EXISTS webhook_deliveries_enqueue();
DROP TABLE IF EXISTS webhooks;
DROP VIEW IF EXISTS audit_principals;
ALTER TABLE resource_environments DROP CONSTRAINT IF EXISTS resource_environments_job_paused_audit_fk;
ALTER TABLE secrets DROP CONSTRAINT IF EXISTS secrets_created_by_audit_fk,
    DROP CONSTRAINT IF EXISTS secrets_updated_by_audit_fk;
DROP INDEX IF EXISTS deployments_requested_by_audit_idx, deployments_canceled_by_audit_idx,
    builds_requested_by_audit_idx, builds_canceled_by_audit_idx, resource_environments_job_paused_audit_idx,
    secrets_created_by_audit_idx, secrets_updated_by_audit_idx;
ALTER TABLE deployment_requests DROP CONSTRAINT IF EXISTS deployments_requested_by_audit_fk,

    DROP CONSTRAINT IF EXISTS deployments_canceled_by_audit_fk;
ALTER TABLE builds DROP CONSTRAINT IF EXISTS builds_requested_by_audit_fk,
    DROP CONSTRAINT IF EXISTS builds_canceled_by_audit_fk;
DROP FUNCTION IF EXISTS events_matching(UUID, BOOLEAN, TEXT[], UUID, UUID, UUID[], BOOLEAN, UUID, UUID, TIMESTAMPTZ, TIMESTAMPTZ, BIGINT, BIGINT, TEXT[], TEXT[], TEXT[], TEXT[], TEXT[], TEXT[], TEXT);
DROP FUNCTION IF EXISTS audit_matching(UUID, BOOLEAN, TEXT[], UUID, UUID, UUID, UUID, TEXT, TIMESTAMPTZ, TIMESTAMPTZ, BIGINT, BIGINT, TEXT, UUID);
DROP TABLE IF EXISTS audit_log;
DROP TABLE IF EXISTS events;
DROP SEQUENCE IF EXISTS record_seq;
DROP TABLE IF EXISTS event_stream_counter;
DROP FUNCTION IF EXISTS audit_log_expire(TIMESTAMPTZ, BIGINT, INT);
DROP FUNCTION IF EXISTS audit_log_reject_update();
DROP FUNCTION IF EXISTS audit_log_reject_delete();
DROP FUNCTION IF EXISTS audit_log_enqueue_webhooks();
DROP FUNCTION IF EXISTS events_reject_update();
DROP FUNCTION IF EXISTS events_enqueue_webhooks();
DROP TYPE IF EXISTS producer_type;
DROP TYPE IF EXISTS credential_type;
DROP TYPE IF EXISTS principal_type;
DROP TYPE IF EXISTS audit_outcome;
DROP TYPE IF EXISTS webhook_kind;
DROP FUNCTION IF EXISTS event_title;
DROP FUNCTION IF EXISTS event_severity;
DROP FUNCTION IF EXISTS event_region;
