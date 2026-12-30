-- +goose Up
-- Deployment status enum
CREATE TYPE deployment_status AS ENUM (
    'building',
    'deploying',
    'running',
    'degraded',
    'failed',
    'canceled',
    'superseded'
);

-- One region of a deployment; pending waits for the deployment's build.
CREATE TYPE placement_status AS ENUM (
    'pending',
    'deploying',
    'running',
    'degraded',
    'failed',
    'canceled',
    'superseded'
);

-- +goose StatementBegin
-- Whether a deployment or one of its regions has ended. Takes either status as text, since
-- deployments and regions use different enums.
CREATE FUNCTION rollout_ended (status TEXT) RETURNS BOOLEAN LANGUAGE sql IMMUTABLE AS $$
    SELECT status IN ('failed', 'canceled', 'superseded')
$$;
-- +goose StatementEnd

CREATE TYPE deployment_trigger AS ENUM ('deploy', 'redeploy', 'rollback', 'scale', 'push');

-- Resource type enum
CREATE TYPE resource_type AS ENUM (
    'service',
    'database',
    'cache',
    'queue',
    'bucket',
    'job'
);

-- Where a job's run stands; it only moves forward, from pending or running to one terminal outcome.
-- A missed run is a scheduled time that started no run; it is terminal from the start.
CREATE TYPE job_run_outcome AS ENUM (
    'pending',
    'running',
    'succeeded',
    'failed',
    'timed_out',
    'canceled',
    'missed'
);

-- +goose StatementBegin
-- How far a run outcome has moved: pending, then running, then a terminal outcome. A missed time
-- ranks lowest, so a report of a run for that time replaces it.
CREATE FUNCTION job_outcome_rank (outcome job_run_outcome) RETURNS INT LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE outcome WHEN 'missed' THEN -1 WHEN 'pending' THEN 0 WHEN 'running' THEN 1 ELSE 2 END
$$;
-- +goose StatementEnd

CREATE TYPE job_run_trigger AS ENUM ('schedule', 'manual');

CREATE TYPE job_missed_reason AS ENUM (
    'cluster_down',
    'still_running',
    'backlog',
    'schedule_changed'
);

CREATE TYPE build_status AS ENUM (
    'awaiting_upload',
    'queued',
    'running',
    'succeeded',
    'failed',
    'canceled'
);

-- Domain source enum (who manages the domain)
CREATE TYPE domain_source AS ENUM ('app');

-- A preview environment is a copy of a base environment, built from one git ref and deleted when
-- it expires or its pull request closes. Every other environment is standard.
CREATE TYPE environment_kind AS ENUM ('standard', 'preview');

CREATE TYPE cluster_role AS ENUM ('apps', 'builds', 'all');

-- Environments: workspace-level isolation concept
CREATE TABLE
    environments (
        id UUID PRIMARY KEY DEFAULT uuidv7 (),
        workspace_id UUID NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
        slug TEXT NOT NULL CHECK (slug ~ '^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$'),
        name TEXT NOT NULL CHECK (char_length(name) <= 63 AND name ~ '\S'),
        description TEXT,
        created_by UUID NOT NULL,
        revision BIGINT NOT NULL DEFAULT 0,
        created_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
        updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
        kind environment_kind NOT NULL DEFAULT 'standard',
        UNIQUE (workspace_id, slug),
        UNIQUE (id, workspace_id)
    );

CREATE UNIQUE INDEX uniq_environments_workspace_lower_name ON environments (workspace_id, lower(name));

CREATE INDEX IF NOT EXISTS idx_environments_workspace_id_created_at ON environments (workspace_id, created_at);

CREATE INDEX idx_environments_created_by ON environments (created_by);

-- One data-encryption key per environment, wrapped by the configured key provider
CREATE TABLE
    environment_keys (
        environment_id UUID PRIMARY KEY REFERENCES environments (id) ON DELETE CASCADE,
        provider TEXT NOT NULL,
        kek_id TEXT NOT NULL,
        wrapped_dek BYTEA NOT NULL,
        format_version SMALLINT NOT NULL DEFAULT 1,
        created_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
        rewrapped_at TIMESTAMPTZ
    );

CREATE TABLE preview_environments (
    environment_id UUID PRIMARY KEY REFERENCES environments (id) ON DELETE CASCADE,
    workspace_id UUID NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    -- the standard environment the preview copies; deleting it tears its previews down
    base_environment_id UUID NOT NULL REFERENCES environments (id),
    -- owner/name of the GitHub repository a pull request preview builds, empty for one made from the
    -- CLI; git_ref is the branch or tag it deploys
    repository TEXT NOT NULL,
    git_ref TEXT NOT NULL,
    -- the pull request the preview belongs to; NULL for a preview created from a branch
    pull_request INT,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX preview_environments_pull_request_idx
    ON preview_environments (workspace_id, repository, pull_request) WHERE pull_request IS NOT NULL;

CREATE INDEX preview_environments_workspace_idx ON preview_environments (workspace_id);

CREATE INDEX preview_environments_base_idx ON preview_environments (base_environment_id);

CREATE INDEX preview_environments_expires_at_idx ON preview_environments (expires_at, environment_id);

-- A pull_request event finds the previews of its pull request across workspaces.
CREATE INDEX preview_environments_repository_idx
    ON preview_environments (lower(repository), pull_request) WHERE pull_request IS NOT NULL;

-- What one person chose for how Loco looks: a row for their account, and one per workspace and
-- environment where they changed something. settings holds only what they changed, as the JSON of the
-- scope's preferences message in proto/loco/user/v1/preferences.proto.
CREATE TABLE user_preferences (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    workspace_id UUID REFERENCES workspaces(id) ON DELETE CASCADE,
    environment_id UUID REFERENCES environments(id) ON DELETE CASCADE,
    settings JSONB NOT NULL,
    CHECK (num_nonnulls(workspace_id, environment_id) <= 1),
    UNIQUE NULLS NOT DISTINCT (user_id, workspace_id, environment_id)
);

CREATE INDEX user_preferences_workspace_idx ON user_preferences (workspace_id) WHERE workspace_id IS NOT NULL;
CREATE INDEX user_preferences_environment_idx ON user_preferences (environment_id) WHERE environment_id IS NOT NULL;

CREATE TABLE regions (code TEXT PRIMARY KEY);

-- Clusters table
CREATE TABLE
    clusters (
        id UUID PRIMARY KEY DEFAULT uuidv7 (),
        name TEXT NOT NULL,
        cluster_key UUID UNIQUE,
        removed_at TIMESTAMPTZ,
        region TEXT NOT NULL REFERENCES regions (code),
        provider TEXT NOT NULL,
        is_active BOOLEAN NOT NULL,
        is_default BOOLEAN NOT NULL,
        endpoint TEXT,
        platforms TEXT[] NOT NULL DEFAULT '{}',
        agent_version TEXT,
        sync_generation BIGINT NOT NULL DEFAULT 0,
        domains TEXT[] NOT NULL DEFAULT '{}',
        -- reported by the agent: the cluster runs the shared pool that holds buckets
        object_store BOOLEAN NOT NULL DEFAULT false,
        -- reported by the agent: the public IPs or hostnames of the cluster's gateway
        gateway_addresses TEXT[] NOT NULL DEFAULT '{}',
        agent_public_key BYTEA CHECK (octet_length(agent_public_key) = 32),
        join_token_hash TEXT UNIQUE,
        join_token_expires_at TIMESTAMPTZ,
        join_token_used_at TIMESTAMPTZ,
        -- reported by the agent from its install; 'all' until the agent first registers
        role cluster_role NOT NULL DEFAULT 'all',
        created_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
        updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW ()
    );

CREATE INDEX idx_clusters_region ON clusters (region);

CREATE INDEX idx_clusters_is_active ON clusters (is_active);

-- The latest heartbeat, in its own row so a heartbeat never waits for a write that locks the cluster.
CREATE TABLE
    cluster_heartbeats (
        cluster_id UUID PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
        last_heartbeat TIMESTAMPTZ NOT NULL,
        health_status TEXT NOT NULL CHECK (
            health_status IN ('healthy', 'unhealthy', 'degraded')
        ),
        -- Set to the last heartbeat heard while cluster.silent is outstanding; cleared by cluster.recovered.
        silent_since TIMESTAMPTZ,
        capacity_reported_at TIMESTAMPTZ,
        reported_cpu_millicores BIGINT NOT NULL DEFAULT 0,
        requested_cpu_millicores BIGINT NOT NULL DEFAULT 0,
        reported_memory_bytes BIGINT NOT NULL DEFAULT 0,
        requested_memory_bytes BIGINT NOT NULL DEFAULT 0,
        capacity_pods INTEGER NOT NULL DEFAULT 0,
        assigned_pods INTEGER NOT NULL DEFAULT 0,
        running_pods INTEGER NOT NULL DEFAULT 0,
        -- The free room of each schedulable node in the latest capacity report, as capacity.Node values.
        capacity_nodes JSONB NOT NULL DEFAULT '[]',
        health_message TEXT NOT NULL DEFAULT ''
    );


-- A serving cluster is active, not removed and heard from within silent_after_seconds; its DNS records follow it.
-- +goose StatementBegin
CREATE FUNCTION cluster_is_serving(active boolean, removed_at timestamptz, heartbeat timestamptz, silent_after_seconds double precision)
RETURNS boolean LANGUAGE sql AS $$
    SELECT active AND removed_at IS NULL
        AND heartbeat >= clock_timestamp() - make_interval(secs => silent_after_seconds);
$$;
-- +goose StatementEnd

-- An eligible cluster takes new placements: it is serving and reported itself healthy.
-- +goose StatementBegin
CREATE FUNCTION cluster_is_eligible(active boolean, removed_at timestamptz, health text, heartbeat timestamptz, silent_after_seconds double precision)
RETURNS boolean LANGUAGE sql AS $$
    SELECT cluster_is_serving(active, removed_at, heartbeat, silent_after_seconds) AND health = 'healthy';
$$;
-- +goose StatementEnd


CREATE TABLE
    cluster_assertions (
        cluster_id UUID NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
        jti TEXT NOT NULL,
        expires_at TIMESTAMPTZ NOT NULL,
        PRIMARY KEY (cluster_id, jti)
    );

CREATE INDEX idx_cluster_assertions_expires_at ON cluster_assertions (expires_at);

-- Resources table
CREATE TABLE
    resources (
        id UUID PRIMARY KEY DEFAULT uuidv7 (),
        workspace_id UUID NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
        slug TEXT NOT NULL CHECK (slug ~ '^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$'),
        name TEXT NOT NULL CHECK (char_length(name) <= 63 AND name ~ '\S'),
        type resource_type NOT NULL,
        description TEXT NOT NULL,
        partial TEXT CHECK (partial ~ '^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$'),
        created_by UUID NOT NULL,
        created_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
        updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
        UNIQUE (workspace_id, slug),
        UNIQUE (id, workspace_id)
    );

CREATE UNIQUE INDEX uniq_resources_workspace_lower_name ON resources (workspace_id, lower(name));

CREATE INDEX IF NOT EXISTS idx_resources_workspace_created_id_desc ON resources (workspace_id, created_at DESC, id DESC);

CREATE TYPE service_map_icon AS ENUM (
    'service',
    'web',
    'api',
    'worker',
    'proxy',
    'gateway',
    'auth',
    'search'
);

-- What is saved about a resource's box on an environment's service map. The first save that moves a
-- box stores a place for every box. x and y are the top left corner, NULL for a box the map places;
-- icon is NULL while the resource's type decides it. A cleared box without an icon has neither.
CREATE TABLE service_map_boxes (
    environment_id UUID NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    resource_id UUID NOT NULL REFERENCES resources (id) ON DELETE CASCADE,
    x INT,
    y INT,
    icon service_map_icon,
    PRIMARY KEY (environment_id, resource_id),
    CHECK (num_nonnulls(x, y) <> 1)
);

CREATE INDEX service_map_boxes_resource_idx ON service_map_boxes (resource_id);

-- Desired runtime configuration belongs to one resource in one environment. The workspace
-- key makes it impossible to attach a resource to another workspace's environment.
CREATE TABLE resource_environments (
    resource_id UUID NOT NULL,
    environment_id UUID NOT NULL,
    workspace_id UUID NOT NULL,
    spec JSONB NOT NULL,
    spec_version INT NOT NULL,
    -- increases whenever spec changes, which the region and job settings forms check
    revision BIGINT NOT NULL DEFAULT 1,
    -- what a service or job runs: RunSettings, its image, variables as written, command and args
    run JSONB NOT NULL DEFAULT '{}',
    -- increases whenever run changes
    run_revision BIGINT NOT NULL DEFAULT 1,
    restart_policy TEXT,
    max_restarts INT,
    deploy_timeout_seconds INT,
    -- the audit record of the action that paused a job; NULL while it is not paused
    job_paused_audit_id UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
    PRIMARY KEY (resource_id, environment_id),
    FOREIGN KEY (resource_id, workspace_id) REFERENCES resources (id, workspace_id) ON DELETE CASCADE,
    FOREIGN KEY (environment_id, workspace_id) REFERENCES environments (id, workspace_id) ON DELETE CASCADE
);

CREATE INDEX idx_resource_environments_environment ON resource_environments (environment_id, workspace_id);

CREATE INDEX idx_resource_environments_resource_workspace ON resource_environments (resource_id, workspace_id);

-- A row connects one organization to a GitHub App installation, and several organizations can
-- connect the same installation.
CREATE TABLE github_installations (
    -- GitHub's installation ID
    id BIGINT NOT NULL,
    org_id UUID NOT NULL REFERENCES organizations (id) ON DELETE CASCADE,
    account_login TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
    PRIMARY KEY (id, org_id)
);

-- One installation per organization and account: reinstalling the app replaces the older one.
CREATE UNIQUE INDEX uniq_github_installations_org_account ON github_installations (org_id, lower(account_login));

-- The repository a resource builds from in one environment, read through its own organization's
-- connection, so moving or removing one organization's connection reaches only its own sources.
CREATE TABLE github_sources (
    resource_id UUID NOT NULL,
    environment_id UUID NOT NULL,
    installation_id BIGINT NOT NULL,
    repository TEXT NOT NULL,
    branch TEXT NOT NULL,
    folder TEXT NOT NULL,
    dockerfile_path TEXT,
    -- Whether a push to the branch builds and deploys it
    auto_deploy BOOLEAN NOT NULL DEFAULT TRUE,
    org_id UUID NOT NULL,
    PRIMARY KEY (resource_id, environment_id),
    FOREIGN KEY (resource_id, environment_id) REFERENCES resource_environments (resource_id, environment_id) ON DELETE CASCADE,
    CONSTRAINT github_sources_connection_fkey FOREIGN KEY (org_id, installation_id)
        REFERENCES github_installations (org_id, id) ON UPDATE CASCADE ON DELETE CASCADE
);

CREATE INDEX github_sources_connection_idx ON github_sources (org_id, installation_id);

-- A push or pull_request event finds the sources building from its repository through the installation.
CREATE INDEX github_sources_repository_idx ON github_sources (installation_id, lower(repository));

-- A GitHub push delivery that queued deploys, kept so a redelivery of it queues nothing.
CREATE TABLE github_deliveries (
    id UUID PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW ()
);

CREATE INDEX idx_github_deliveries_created_at ON github_deliveries (created_at);

-- Secret values of one environment, AES-256-GCM ciphertext under the environment's data-encryption key
CREATE TABLE
    secrets (
        id UUID PRIMARY KEY DEFAULT uuidv7 (),
        environment_id UUID NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
        -- the bucket whose application key the row holds; NULL for a secret people set
        resource_id UUID,
        name TEXT NOT NULL CHECK (name ~ '^[A-Za-z_][A-Za-z0-9_]*$'),
        version INT NOT NULL DEFAULT 1 CHECK (version > 0),
        nonce BYTEA NOT NULL,
        ciphertext BYTEA NOT NULL,
        format_version SMALLINT NOT NULL DEFAULT 1,
        created_by_audit_id UUID NOT NULL,
        updated_by_audit_id UUID NOT NULL,
        created_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
        updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
        UNIQUE (environment_id, name),
        FOREIGN KEY (resource_id, environment_id) REFERENCES resource_environments (resource_id, environment_id) ON DELETE CASCADE
    );

CREATE INDEX idx_secrets_resource ON secrets (resource_id, environment_id);

-- A bucket in one environment: its name in S3 requests and its application keys, whose secret
-- halves are secrets rows the bucket owns. The previous pair works until previous_expires_at.
-- A cluster's buckets share one object store; a name is unique across every cluster.
CREATE TABLE buckets (
    resource_id UUID NOT NULL,
    environment_id UUID NOT NULL,
    bucket_name TEXT NOT NULL UNIQUE CHECK (bucket_name ~ '^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$'),
    access_key_id TEXT NOT NULL,
    keys_created_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
    previous_access_key_id TEXT,
    previous_expires_at TIMESTAMPTZ,
    PRIMARY KEY (resource_id, environment_id),
    FOREIGN KEY (resource_id, environment_id) REFERENCES resource_environments (resource_id, environment_id) ON DELETE CASCADE,
    CHECK ((previous_access_key_id IS NULL) = (previous_expires_at IS NULL))
);

-- ListEnvironmentTargets joins an environment's buckets.
CREATE INDEX idx_buckets_environment ON buckets (environment_id);

-- What every bucket of an organization stored together at the latest complete count, how many of its
-- placed buckets the latest count missed, and whether its buckets' writes are paused; an organization
-- without a row stores nothing counted and writes freely.
CREATE TABLE org_bucket_storage (
    org_id UUID PRIMARY KEY REFERENCES organizations (id) ON DELETE CASCADE,
    used_bytes BIGINT NOT NULL CHECK (used_bytes >= 0),
    uncounted_buckets INT NOT NULL CHECK (uncounted_buckets >= 0),
    -- since when the count has missed some of the organization's buckets; NULL while it counts them all
    uncounted_since TIMESTAMPTZ,
    writes_paused BOOLEAN NOT NULL DEFAULT false,
    CHECK ((uncounted_buckets = 0) = (uncounted_since IS NULL))
);

CREATE TABLE
    resource_domains (
        id UUID PRIMARY KEY DEFAULT uuidv7 (),
        resource_id UUID NOT NULL,
        environment_id UUID NOT NULL,
        domain TEXT NOT NULL UNIQUE,
        domain_source domain_source NOT NULL,
        subdomain_label TEXT,
        app_domain TEXT,
        created_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
        updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
        FOREIGN KEY (resource_id, environment_id) REFERENCES resource_environments (resource_id, environment_id) ON DELETE CASCADE,
        CONSTRAINT uniq_resource_domain_per_environment UNIQUE (resource_id, environment_id),
        CONSTRAINT domain_source_check CHECK (
            (
                domain_source = 'app'
                AND subdomain_label IS NOT NULL
                AND app_domain IS NOT NULL
            )
        )
    );

CREATE INDEX idx_resource_domains_environment_id ON resource_domains (environment_id);

-- Ensure app subdomain uniqueness
CREATE UNIQUE INDEX uniq_app_subdomain ON resource_domains (app_domain, subdomain_label)
WHERE
    domain_source = 'app';

CREATE TYPE deployment_actor_type AS ENUM ('user', 'api_token');

CREATE TYPE deployment_method AS ENUM ('api_token', 'cli', 'web');

-- One rollout request for a resource in an environment; its placements fan it out per region.
CREATE TABLE
    deployment_requests (
        id UUID PRIMARY KEY DEFAULT uuidv7 (),
        resource_id UUID NOT NULL REFERENCES resources (id) ON DELETE CASCADE,
        environment_id UUID NOT NULL REFERENCES environments (id),
        spec JSONB NOT NULL,
        build_id UUID,
        image_repository TEXT NOT NULL DEFAULT '',
        image_digest TEXT NOT NULL DEFAULT '',
        image_tag TEXT NOT NULL DEFAULT '',
        spec_version INT NOT NULL,
        trigger deployment_trigger NOT NULL,
        source_deployment_id UUID REFERENCES deployment_requests (id) ON DELETE SET NULL,
        requested_by_audit_id UUID NOT NULL,
        canceled_by_audit_id UUID,
        commit_sha TEXT,
        commit_dirty BOOLEAN NOT NULL DEFAULT false,
        -- the variables with references to other resources resolved, as plain values and as
        -- templates that still reference secrets
        plain_env JSONB NOT NULL DEFAULT '{}',
        secret_env JSONB NOT NULL DEFAULT '{}',
        activity_seq BIGINT NOT NULL DEFAULT 0,
        -- the W3C trace context of the request that created the deployment
        traceparent TEXT,
        -- the client's idempotency key for the request that created the deployment, and a SHA-256
        -- of that request; a retry with the key gets this deployment back
        idempotency_key TEXT,
        request_hash BYTEA,
        -- insert time, which orders the deployment_requests of a resource
        created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp (),
        -- when the deployment first became ready
        started_at TIMESTAMPTZ,
        completed_at TIMESTAMPTZ,
        updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
        CHECK ((idempotency_key IS NULL) = (request_hash IS NULL))
    );

-- One deployment per idempotency key of a resource in an environment.
CREATE UNIQUE INDEX uniq_deployment_requests_idempotency_key ON deployment_requests (resource_id, environment_id, idempotency_key)
WHERE idempotency_key IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_deployment_requests_resource_created_id_desc ON deployment_requests (resource_id, created_at DESC, id DESC);

CREATE INDEX idx_deployment_requests_environment_created_id_desc ON deployment_requests (environment_id, created_at DESC, id DESC);

CREATE INDEX idx_deployment_requests_resource_environment_created_id_desc ON deployment_requests (resource_id, environment_id, created_at DESC, id DESC);

CREATE INDEX idx_deployment_requests_build_id ON deployment_requests (build_id);

CREATE INDEX idx_deployment_requests_image ON deployment_requests (resource_id, image_repository, image_digest);

CREATE INDEX idx_deployment_requests_source_deployment_id ON deployment_requests (source_deployment_id);

-- A region's last finish. Reactivation replaces this row at its next finish.
CREATE TABLE deployment_region_results (
    deployment_id UUID NOT NULL REFERENCES deployment_requests(id) ON DELETE CASCADE,
    region TEXT NOT NULL,
    cluster_id UUID NOT NULL REFERENCES clusters(id) ON DELETE RESTRICT,
    outcome placement_status NOT NULL,
    superseded_by UUID REFERENCES deployment_requests(id) ON DELETE SET NULL,
    deployed BOOLEAN NOT NULL DEFAULT false,
    placed_at TIMESTAMPTZ,
    started_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    revision BIGINT NOT NULL DEFAULT 0,
    snapshot JSONB NOT NULL DEFAULT '{}',
    PRIMARY KEY (deployment_id, region)
);
CREATE INDEX deployment_region_results_cluster ON deployment_region_results(cluster_id);
CREATE INDEX deployment_region_results_replacement ON deployment_region_results(superseded_by);

CREATE TABLE deployment_activity (
    deployment_id UUID NOT NULL REFERENCES deployment_requests (id) ON DELETE CASCADE,
    seq BIGINT NOT NULL,
    revision BIGINT NOT NULL,
    at TIMESTAMPTZ NOT NULL,
    severity TEXT NOT NULL,
    replica_uid TEXT NOT NULL DEFAULT '',
    replica_name TEXT NOT NULL DEFAULT '',
    message TEXT NOT NULL,
    -- The cause in plain words and the numbers the entry reports; unset facts are NULL.
    detail TEXT NOT NULL DEFAULT '',
    exit_code INTEGER,
    restarts INTEGER,
    max_restarts INTEGER,
    -- NULL for an entry about the whole deployment, such as its build
    cluster_id UUID REFERENCES clusters (id) ON DELETE RESTRICT,
    region TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (deployment_id, seq)
);

CREATE INDEX deployment_activity_cluster_id_idx ON deployment_activity (cluster_id) WHERE cluster_id IS NOT NULL;

CREATE TABLE
    placements (
        id UUID PRIMARY KEY DEFAULT uuidv7 (),
        resource_id UUID NOT NULL,
        cluster_id UUID NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
        region TEXT NOT NULL,
        deployment_id UUID REFERENCES deployment_requests (id) ON DELETE SET NULL,
        pending_deployment_id UUID REFERENCES deployment_requests(id) ON DELETE SET NULL,
        -- Only placements own current region state; results freeze its last finish.
        status placement_status NOT NULL DEFAULT 'deploying',
        deployed BOOLEAN NOT NULL DEFAULT false,
        placed_at TIMESTAMPTZ,
        started_at TIMESTAMPTZ,
        completed_at TIMESTAMPTZ,
        -- Unaccounted admissions survive replacement until the cluster's capacity report includes them.
        capacity_holds JSONB NOT NULL DEFAULT '[]',
        reported_deployment_id UUID REFERENCES deployment_requests(id) ON DELETE SET NULL,
        rollout JSONB NOT NULL DEFAULT '{}',
        environment_id UUID NOT NULL,
        -- variables whose templates reference secrets, rendered when the placement is sent
        secret_env JSONB NOT NULL DEFAULT '{}',
        -- desired_revision identifies persisted intent, applied_revision its acknowledged apply,
        -- observed_revision the latest accepted cluster observation; none identifies a deployment.
        -- Zero desired_revision means a first build has not produced cluster intent yet.
        desired_revision BIGINT NOT NULL DEFAULT 1 CHECK (desired_revision >= 0),
        desired_spec JSONB,
        desired_deleted BOOLEAN NOT NULL DEFAULT false,
        -- the last restart, sent with every revision so deploys and cancels keep the restarted replicas
        restarted_at TIMESTAMPTZ,
        applied_revision BIGINT NOT NULL DEFAULT 0,
        applied_error TEXT,
        retry_after TIMESTAMPTZ,
        apply_attempts INT NOT NULL DEFAULT 0,
        apply_failed BOOLEAN NOT NULL DEFAULT false,
        observed_revision BIGINT NOT NULL DEFAULT 0,
        ready_replicas INT NOT NULL DEFAULT 0,
        problem_reason TEXT NOT NULL DEFAULT '',
        status_updated_at TIMESTAMPTZ,
        -- The last observed transition is a timestamped fact, never the source of current region status.
        region_transition_to TEXT NOT NULL DEFAULT '',
        region_transition_at TIMESTAMPTZ,
        -- a job placement's next scheduled time, as the cluster last reported it
        job_next_run_at TIMESTAMPTZ,
        -- deployments run by held Jobs on the cluster, as its last inventory listed them
        job_held_deployment_ids UUID[] NOT NULL DEFAULT '{}',
        created_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
        updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
        UNIQUE (resource_id, environment_id, cluster_id),
        CHECK (desired_deleted OR desired_spec IS NOT NULL OR pending_deployment_id IS NOT NULL),
        CHECK (desired_spec IS NULL OR desired_revision > 0)
    );

-- A build-only reservation has no application spec and cannot occupy a live application slot.
CREATE UNIQUE INDEX idx_placements_live_region ON placements (resource_id, environment_id, region)
WHERE NOT desired_deleted AND desired_spec IS NOT NULL;

-- One run of a job in one region. A scheduled run is known by its Job's UID; a Run now
-- request waits as pending, without one, until its cluster starts the Job.
CREATE TABLE
    job_runs (
        id UUID PRIMARY KEY DEFAULT uuidv7 (),
        resource_id UUID NOT NULL REFERENCES resources (id) ON DELETE CASCADE,
        environment_id UUID NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
        cluster_id UUID NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
        region TEXT NOT NULL,
        -- the version the run executes; NULL for a pending run until its Job starts
        deployment_id UUID REFERENCES deployment_requests (id) ON DELETE SET NULL,
        job_uid TEXT UNIQUE,
        job_name TEXT NOT NULL DEFAULT '',
        trigger job_run_trigger NOT NULL,
        requested_by_audit_id UUID,
        canceled_by_audit_id UUID,
        scheduled_at TIMESTAMPTZ NOT NULL,
        started_at TIMESTAMPTZ,
        finished_at TIMESTAMPTZ,
        outcome job_run_outcome NOT NULL,
        message TEXT NOT NULL DEFAULT '',
        missed_reason job_missed_reason,
        -- the run still going when a still_running missed run was due
        blocked_by_run_id UUID REFERENCES job_runs (id) ON DELETE SET NULL,
        created_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
        updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
        CONSTRAINT job_runs_scheduled_run_has_job CHECK (trigger = 'manual' OR outcome = 'missed' OR job_uid IS NOT NULL),
        CHECK ((outcome = 'missed') = (missed_reason IS NOT NULL)),
        CHECK (blocked_by_run_id IS NULL OR missed_reason = 'still_running')
    );

-- A scheduled time has one row per placement, run or missed, however often its cluster reports it.
CREATE UNIQUE INDEX idx_job_runs_scheduled ON job_runs (resource_id, environment_id, cluster_id, scheduled_at)
WHERE
    trigger = 'schedule';

CREATE INDEX idx_job_runs_blocked_by_run_id ON job_runs (blocked_by_run_id);

CREATE INDEX idx_job_runs_resource_environment_scheduled ON job_runs (resource_id, environment_id, scheduled_at DESC, id DESC);

CREATE INDEX idx_job_runs_unfinished ON job_runs (resource_id, environment_id, cluster_id)
WHERE
    outcome IN ('pending', 'running');

CREATE INDEX idx_job_runs_finished ON job_runs (resource_id, environment_id, cluster_id, finished_at DESC, id DESC)
WHERE
    outcome IN ('succeeded', 'failed', 'timed_out');

-- the newest finished run of a job in an environment over every region
CREATE INDEX idx_job_runs_environment_finished ON job_runs (resource_id, environment_id, finished_at DESC NULLS LAST, id DESC)
WHERE
    outcome IN ('succeeded', 'failed', 'timed_out');

CREATE INDEX idx_job_runs_deployment_id ON job_runs (deployment_id);

CREATE INDEX idx_job_runs_cluster_id ON job_runs (cluster_id);

-- An environment's runs, newest scheduled first.
CREATE INDEX idx_job_runs_environment_scheduled ON job_runs (environment_id, scheduled_at DESC, id DESC);

-- One pod of a run, keyed by its UID so a repeated report updates it in place.
CREATE TABLE
    job_run_attempts (
        run_id UUID NOT NULL REFERENCES job_runs (id) ON DELETE CASCADE,
        pod_uid TEXT NOT NULL,
        pod_name TEXT NOT NULL,
        started_at TIMESTAMPTZ,
        finished_at TIMESTAMPTZ,
        exit_code INT,
        reason TEXT NOT NULL DEFAULT '',
        PRIMARY KEY (run_id, pod_uid)
    );

-- A deployment's regional state is its current placement, pending build, or last result.
-- Each deployment's regions come from rows looked up by its ID.
CREATE VIEW deployment_regions AS
SELECT d.id AS deployment_id, i.cluster_id, i.region,
       CASE WHEN resource.type IN ('job', 'bucket') THEN 1 ELSE (d.spec->'regions'->i.region->>'minReplicas')::int END::int AS desired_replicas,
       i.status::placement_status AS status,
       i.deployed, i.placed_at, i.started_at, i.completed_at, i.replacement AS superseded_by,
       concat_ws('@', concat_ws(':', d.image_repository, NULLIF(d.image_tag,'')), NULLIF(d.image_digest,''))::text AS image,
       i.revision, i.snapshot
FROM deployment_requests d
JOIN resources resource ON resource.id = d.resource_id
CROSS JOIN LATERAL (
    SELECT DISTINCT ON (region) * FROM (
        SELECT r.cluster_id, r.region, r.outcome AS status, r.deployed,
               r.placed_at, r.started_at, r.completed_at,
               COALESCE(report.observed_revision,r.revision) AS revision,
               COALESCE(report.rollout,r.snapshot) AS snapshot, r.superseded_by AS replacement, 0 AS priority
        FROM deployment_region_results r
        LEFT JOIN placements report ON report.reported_deployment_id = r.deployment_id
          AND report.cluster_id = r.cluster_id AND report.region = r.region
          AND r.outcome IN ('deploying','running','degraded','canceled')
        WHERE r.deployment_id = d.id
        UNION ALL
        SELECT p.cluster_id, p.region, p.status, p.deployed,
               p.placed_at, p.started_at, p.completed_at, p.desired_revision,
               CASE WHEN p.reported_deployment_id = p.deployment_id THEN p.rollout ELSE '{}'::jsonb END, NULL::uuid, 1
        FROM placements p WHERE p.deployment_id = d.id AND NOT p.desired_deleted
        UNION ALL
        SELECT p.cluster_id, p.region, 'pending'::placement_status, false,
               NULL::timestamptz, NULL::timestamptz, NULL::timestamptz, 0::bigint, '{}'::jsonb, NULL::uuid, 2
        FROM placements p WHERE p.pending_deployment_id = d.id
    ) inputs
    ORDER BY region, priority DESC
) i;

-- The aggregate always returns one row, and PostgreSQL skips an unused LEFT JOIN, so a query that
-- reads neither status nor ready does not compute them.
CREATE VIEW deployments AS
SELECT d.*, state.status,
       (state.status IN ('running','degraded') AND NOT EXISTS (
           SELECT 1 FROM deployment_regions r WHERE r.deployment_id = d.id
           AND r.status IN ('running','degraded') AND NOT r.deployed))::boolean AS ready
FROM deployment_requests d
LEFT JOIN LATERAL (
    SELECT CASE
        WHEN d.canceled_by_audit_id IS NOT NULL OR count(*) FILTER (WHERE r.status <> 'canceled') = 0 THEN 'canceled'
        WHEN bool_and(r.status = 'pending') FILTER (WHERE r.status <> 'canceled') THEN 'building'
        WHEN bool_or(r.status = 'failed') THEN 'failed'
        WHEN bool_or(r.status IN ('pending','deploying')) THEN 'deploying'
        WHEN bool_or(r.status = 'degraded') THEN 'degraded'
        WHEN bool_or(r.status = 'running') THEN 'running'
        ELSE 'superseded' END::deployment_status AS status
    FROM deployment_regions r WHERE r.deployment_id = d.id
) state ON true;

-- Whether a cluster holds the bucket: some revision of its placement applied, even if a later one failed, and
-- the placement stays. Only such a bucket reports a size, so only its missing size holds an organization paused.
-- +goose StatementBegin
CREATE FUNCTION bucket_served (resource UUID, environment UUID) RETURNS BOOLEAN LANGUAGE sql STABLE AS $$
    SELECT EXISTS (
        SELECT 1 FROM placements p
        WHERE p.resource_id = resource AND p.environment_id = environment
          AND NOT p.desired_deleted AND p.applied_revision > 0
    )
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION resource_suspended (resource UUID) RETURNS BOOLEAN LANGUAGE sql STABLE AS $$
    SELECT EXISTS (
        SELECT 1 FROM resources r
        JOIN workspaces w ON w.id = r.workspace_id
        JOIN organizations o ON o.id = w.org_id
        WHERE r.id = resource AND o.suspended_at IS NOT NULL
    )
$$;
-- +goose StatementEnd

-- Retain exact observation context through pending revisions and deletion ACKs.
-- Only the read projection invalidates readiness while paused or awaiting a resumed report.
CREATE VIEW placement_observations AS
SELECT p.id AS placement_id, p.resource_id, p.environment_id, p.cluster_id, p.region,
       p.reported_deployment_id, p.rollout AS snapshot,
       CASE WHEN NOT resource_suspended(p.resource_id)
          AND (p.observed_revision = p.desired_revision OR p.ready_replicas > 0)
         THEN COALESCE(p.rollout->'replicas', '[]'::jsonb)
         ELSE '[]'::jsonb END AS replicas
FROM placements p WHERE p.reported_deployment_id IS NOT NULL;

-- Deployments still needed by pending placements, cluster observations or unfinished job work.
CREATE VIEW referenced_deployments AS
SELECT d.id FROM deployment_requests d
WHERE EXISTS (SELECT 1 FROM deployment_regions dp WHERE dp.deployment_id = d.id AND dp.status = 'pending')
   OR EXISTS (SELECT 1 FROM placements p WHERE p.deployment_id = d.id)
   OR EXISTS (SELECT 1 FROM placements p WHERE p.resource_id = d.resource_id AND p.environment_id = d.environment_id
              AND d.id = ANY(p.job_held_deployment_ids))
   OR EXISTS (SELECT 1 FROM job_runs jr WHERE jr.deployment_id = d.id AND jr.outcome IN ('pending', 'running'))
   OR EXISTS (
       SELECT 1 FROM placement_observations ro
       WHERE ro.resource_id = d.resource_id AND ro.environment_id = d.environment_id
         AND (ro.reported_deployment_id = d.id OR EXISTS (
             SELECT 1 FROM jsonb_array_elements(COALESCE(ro.snapshot->'replicas', '[]'::jsonb)) replica
             WHERE replica->>'deployment_id' = d.id::text AND replica->>'state' NOT IN ('Stopped', 'Killed')
         ))
   );

-- The deployment each region of a resource's environment runs or is about to run: the
-- placement's deployment, or a newer one still waiting for its build.
CREATE VIEW live_regions AS
SELECT d.id AS deployment_id, p.resource_id, p.environment_id, p.cluster_id, p.region,
       CASE WHEN r.type IN ('job', 'bucket') THEN 1 ELSE (d.spec->'regions'->p.region->>'minReplicas')::int END::int AS desired_replicas,
       CASE WHEN p.pending_deployment_id IS NOT NULL THEN 'pending'::placement_status ELSE p.status END::placement_status AS status
FROM placements p
JOIN deployment_requests d ON d.id = COALESCE(p.pending_deployment_id,p.deployment_id)
JOIN resources r ON r.id = p.resource_id
WHERE p.pending_deployment_id IS NOT NULL OR NOT p.desired_deleted;

-- What a region's status is derived from: its live deployment, placement, latest report and cluster.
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

-- +goose StatementBegin
-- What overrides a region's replica-based status: a cluster cause, unserved app domains, or '' for none.
CREATE FUNCTION region_status_cause (
    last_heartbeat TIMESTAMPTZ, health_status TEXT, silent_after INTERVAL,
    ready INT, desired INT, placement placement_status, unserved_domains INT
) RETURNS TEXT LANGUAGE sql STABLE AS $$
    SELECT CASE
        WHEN last_heartbeat IS NULL THEN 'cluster_never_reported'
        WHEN now() - last_heartbeat > silent_after THEN 'cluster_silent'
        WHEN health_status IS DISTINCT FROM 'healthy' THEN 'cluster_unhealthy'
        WHEN ready >= desired AND placement <> 'degraded' AND unserved_domains > 0 THEN 'domains_unserved'
        ELSE ''
    END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A job's region status as the ResourceStatus enum name, from its cause, placement and
-- job_state: its pause and newest finished run.
CREATE FUNCTION job_region_status (cause TEXT, placement placement_status, job_state TEXT)
RETURNS TEXT LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE
        WHEN cause IN ('cluster_never_reported', 'cluster_silent', 'cluster_unhealthy') THEN 'RESOURCE_STATUS_UNKNOWN'
        WHEN job_state = 'paused' THEN 'RESOURCE_STATUS_PAUSED'
        WHEN placement IN ('pending', 'deploying') THEN 'RESOURCE_STATUS_DEPLOYING'
        WHEN placement = 'failed' THEN 'RESOURCE_STATUS_UNAVAILABLE'
        WHEN job_state = 'failed' THEN 'RESOURCE_STATUS_DEGRADED'
        ELSE 'RESOURCE_STATUS_HEALTHY'
    END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A region's status as the ResourceStatus enum name, from its cause, replicas and placement; a
-- job (job_state not '') takes job_region_status.
CREATE FUNCTION region_status (cause TEXT, ready INT, desired INT, placement placement_status, job_state TEXT)
RETURNS TEXT LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE
        WHEN job_state <> '' THEN job_region_status(cause, placement, job_state)
        WHEN cause IN ('cluster_never_reported', 'cluster_silent', 'cluster_unhealthy') THEN 'RESOURCE_STATUS_UNKNOWN'
        WHEN cause = 'domains_unserved' THEN 'RESOURCE_STATUS_DEGRADED'
        WHEN ready >= desired AND placement <> 'degraded' THEN 'RESOURCE_STATUS_HEALTHY'
        WHEN ready > 0 THEN 'RESOURCE_STATUS_DEGRADED'
        WHEN placement IN ('pending', 'deploying') THEN 'RESOURCE_STATUS_DEPLOYING'
        ELSE 'RESOURCE_STATUS_UNAVAILABLE'
    END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- An environment's status from its regions' statuses; NULL for no statuses or one that is not a region status.
CREATE FUNCTION environment_status (statuses TEXT[]) RETURNS TEXT LANGUAGE sql IMMUTABLE AS $$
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

-- +goose StatementBegin
-- When a region entered its status: the cluster's last heartbeat while a cluster cause sets it,
-- else the recorded transition into this status, else the placement's last report.
CREATE FUNCTION region_status_since (
    cause TEXT, status TEXT, transition_to TEXT, transition_at TIMESTAMPTZ,
    reported_at TIMESTAMPTZ, last_heartbeat TIMESTAMPTZ
) RETURNS TIMESTAMPTZ LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE
        WHEN cause IN ('cluster_never_reported', 'cluster_silent', 'cluster_unhealthy') THEN last_heartbeat
        WHEN transition_to = status THEN transition_at
        ELSE reported_at
    END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The severity of a region's problem, 0 the worst, or NULL when the region has none: unavailable
-- or degraded, then a failed placement, then a cluster Loco cannot trust.
CREATE FUNCTION region_problem (status TEXT, placement placement_status)
RETURNS INT LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE
        WHEN status IN ('RESOURCE_STATUS_UNAVAILABLE', 'RESOURCE_STATUS_DEGRADED') THEN 0
        WHEN placement = 'failed' THEN 1
        WHEN status = 'RESOURCE_STATUS_UNKNOWN' THEN 2
    END
$$;
-- +goose StatementEnd


-- +goose StatementBegin
-- A Kubernetes quantity such as 250m, .5, 1e3, 256Mi or 1Ei as a non-negative number in its base
-- unit; 0 for one that does not follow the Kubernetes quantity grammar or is negative.
CREATE FUNCTION quantity_value (quantity TEXT) RETURNS NUMERIC LANGUAGE sql IMMUTABLE AS $$
    SELECT COALESCE((
        SELECT m[1]::numeric * CASE COALESCE(m[2], '')
            WHEN '' THEN 1::numeric
            WHEN 'Ki' THEN 1024::numeric WHEN 'Mi' THEN 1048576::numeric
            WHEN 'Gi' THEN 1073741824::numeric WHEN 'Ti' THEN 1099511627776::numeric
            WHEN 'Pi' THEN 1125899906842624::numeric WHEN 'Ei' THEN 1152921504606846976::numeric
            WHEN 'n' THEN 1e-9 WHEN 'u' THEN 1e-6 WHEN 'm' THEN 1e-3
            WHEN 'k' THEN 1e3 WHEN 'M' THEN 1e6 WHEN 'G' THEN 1e9
            WHEN 'T' THEN 1e12 WHEN 'P' THEN 1e15 WHEN 'E' THEN 1e18
        END
        FROM regexp_match(
            quantity,
            '^(\+?(?:[0-9]+\.?[0-9]*|\.[0-9]+)(?:[eE][+-]?[0-9]{1,2})?)(Ki|Mi|Gi|Ti|Pi|Ei|n|u|m|k|M|G|T|P|E)?$'
        ) m
    ), 0)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A Kubernetes CPU quantity in millicores, capped at 9e18; 0 for one that does not parse.
CREATE FUNCTION cpu_millicores (quantity TEXT) RETURNS BIGINT LANGUAGE sql IMMUTABLE AS $$
    SELECT ceil(LEAST(quantity_value(quantity) * 1000, 9e18))::bigint
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A Kubernetes memory quantity in bytes, capped at 9e18; 0 for one that does not parse.
CREATE FUNCTION memory_bytes (quantity TEXT) RETURNS BIGINT LANGUAGE sql IMMUTABLE AS $$
    SELECT ceil(LEAST(quantity_value(quantity), 9e18))::bigint
$$;
-- +goose StatementEnd

CREATE INDEX idx_placements_pending ON placements (cluster_id)
WHERE
    applied_revision < desired_revision;

CREATE INDEX idx_placements_cluster_id ON placements (cluster_id);
CREATE INDEX idx_placements_environment_id ON placements (environment_id);

CREATE INDEX idx_placements_deployment_id ON placements (deployment_id);
CREATE INDEX idx_placements_pending_deployment_id ON placements(pending_deployment_id);
CREATE INDEX idx_placements_reported_deployment_id ON placements(reported_deployment_id);

CREATE TABLE
    placement_windows (
        id UUID PRIMARY KEY DEFAULT uuidv7 (),
        resource_id UUID NOT NULL,
        environment_id UUID NOT NULL,
        cluster_id UUID NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
        workspace_id UUID NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
        placed_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
        removed_at TIMESTAMPTZ,
        CHECK (removed_at IS NULL OR removed_at >= placed_at)
    );

CREATE UNIQUE INDEX uniq_placement_windows_open ON placement_windows (resource_id, environment_id, cluster_id)
WHERE
    removed_at IS NULL;

CREATE INDEX idx_placement_windows_cluster_id ON placement_windows (cluster_id);

CREATE INDEX idx_placement_windows_workspace_id ON placement_windows (workspace_id);

CREATE TABLE
    builds (
        id UUID PRIMARY KEY DEFAULT uuidv7 (),
        resource_id UUID NOT NULL REFERENCES resources (id) ON DELETE CASCADE,
        -- Historical context survives environment deletion, like events.environment_id.
        origin_environment_id UUID,
        cluster_id UUID REFERENCES clusters (id) ON DELETE SET NULL,
        status build_status NOT NULL,
        source_type TEXT NOT NULL CHECK (source_type IN ('upload', 'github')),
        stage TEXT NOT NULL DEFAULT '',
        source_key TEXT NOT NULL UNIQUE,
        source_size BIGINT NOT NULL,
        -- NULL for a Railpack build
        dockerfile_path TEXT,
        context TEXT NOT NULL DEFAULT '.',
        git_commit TEXT,
        git_branch TEXT,
        git_commit_message TEXT,
        -- OWNER/REPO of a build from a saved GitHub source
        git_repository TEXT,
        image_repository TEXT NOT NULL,
        platform TEXT NOT NULL CHECK (platform IN ('linux/amd64', 'linux/arm64')),
        image_digest TEXT,
        cache_digest TEXT,
        message TEXT NOT NULL DEFAULT '',
        requested_by_audit_id UUID NOT NULL,
        canceled_by_audit_id UUID,
        -- the W3C trace context of the request that created the build
        traceparent TEXT,
        created_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
        started_at TIMESTAMPTZ,
        finished_at TIMESTAMPTZ,
        source_deleted_at TIMESTAMPTZ,
        image_deletion_started_at TIMESTAMPTZ,
        image_deletion_attempted_at TIMESTAMPTZ,
        image_deleted_at TIMESTAMPTZ,
        -- The line a Railpack image runs by default: empty when none was detected, NULL when none is recorded.
        start_command TEXT,
        CHECK (image_deleted_at IS NULL OR image_deletion_started_at IS NOT NULL),
        CHECK (
            status <> 'succeeded'
            OR image_digest IS NOT NULL
        )
    );

ALTER TABLE deployment_requests ADD CONSTRAINT deployments_build_id_fkey FOREIGN KEY (build_id) REFERENCES builds (id);

CREATE INDEX idx_builds_resource_created_at ON builds (resource_id, created_at DESC);

CREATE INDEX idx_builds_cluster_id ON builds (cluster_id);

CREATE INDEX idx_builds_cluster_active ON builds (cluster_id)
WHERE
    status IN ('queued', 'running');

CREATE INDEX idx_builds_awaiting_upload ON builds (created_at)
WHERE
    status = 'awaiting_upload';

CREATE INDEX idx_builds_source_undeleted ON builds (finished_at, id)
WHERE
    source_deleted_at IS NULL
    AND status IN ('succeeded', 'failed', 'canceled');

CREATE INDEX idx_builds_succeeded_resource ON builds (resource_id, finished_at DESC, id DESC)
WHERE
    status = 'succeeded';

-- The unfinished builds an environment's deploys started, which its teardown cancels.
CREATE INDEX builds_origin_environment_active_idx ON builds (origin_environment_id)
WHERE
    status IN ('awaiting_upload', 'queued', 'running');

-- An environment's builds, newest first.
CREATE INDEX builds_origin_environment_created_idx ON builds (origin_environment_id, created_at DESC, id DESC);

-- A resource's unfinished builds, which the limit counts for each resource of the organization.
CREATE INDEX builds_active_resource_idx ON builds (resource_id)
WHERE
    status IN ('queued', 'running');

-- The builds waiting for a cluster, in the order they start.
CREATE INDEX builds_waiting_idx ON builds (created_at, id)
WHERE
    status = 'queued'
    AND cluster_id IS NULL;

CREATE TABLE
    registry_credentials (
        id UUID PRIMARY KEY DEFAULT uuidv7 (),
        kind TEXT NOT NULL CHECK (kind IN ('pull', 'build')),
        cluster_id UUID NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
        workspace_id UUID NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
        build_id UUID REFERENCES builds (id) ON DELETE CASCADE,
        secret_hash BYTEA NOT NULL UNIQUE,
        expires_at TIMESTAMPTZ,
        created_at TIMESTAMPTZ NOT NULL DEFAULT NOW (),
        CHECK (
            (
                kind = 'pull'
                AND build_id IS NULL
                AND expires_at IS NOT NULL
            )
            OR (
                kind = 'build'
                AND build_id IS NOT NULL
                AND expires_at IS NULL
            )
        )
    );

CREATE INDEX idx_registry_credentials_expires_at ON registry_credentials (expires_at);

CREATE INDEX idx_registry_credentials_cluster_id ON registry_credentials (cluster_id);

CREATE INDEX idx_registry_credentials_build_id ON registry_credentials (build_id);

CREATE INDEX idx_registry_credentials_workspace_id ON registry_credentials (workspace_id);

-- +goose StatementBegin
CREATE FUNCTION notify_deployment_change() RETURNS trigger AS $$
BEGIN
  PERFORM pg_notify('deployment_activity', NEW.id::text);
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER deployment_change AFTER INSERT OR UPDATE ON deployment_requests
FOR EACH ROW EXECUTE FUNCTION notify_deployment_change();

-- +goose StatementBegin
CREATE FUNCTION notify_deployment_placement_change() RETURNS trigger AS $$
BEGIN
  PERFORM pg_notify('deployment_activity', NEW.deployment_id::text);
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER deployment_placement_change AFTER INSERT OR UPDATE ON deployment_region_results
FOR EACH ROW EXECUTE FUNCTION notify_deployment_placement_change();

-- +goose StatementBegin
CREATE FUNCTION notify_placement_change() RETURNS trigger AS $$
BEGIN
  IF NEW.deployment_id IS NOT NULL THEN PERFORM pg_notify('deployment_activity', NEW.deployment_id::text); END IF;
  IF NEW.pending_deployment_id IS NOT NULL THEN PERFORM pg_notify('deployment_activity', NEW.pending_deployment_id::text); END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd
CREATE TRIGGER placement_change AFTER INSERT OR UPDATE OF deployment_id, pending_deployment_id, status, deployed, desired_revision, rollout ON placements
FOR EACH ROW EXECUTE FUNCTION notify_placement_change();

-- +goose Down
DROP TABLE IF EXISTS registry_credentials;
DROP FUNCTION IF EXISTS memory_bytes;
DROP FUNCTION IF EXISTS cpu_millicores;
DROP FUNCTION IF EXISTS quantity_value;
DROP FUNCTION IF EXISTS region_problem;
DROP FUNCTION IF EXISTS region_status_since;
DROP FUNCTION IF EXISTS environment_status;
DROP FUNCTION IF EXISTS region_status;
DROP FUNCTION IF EXISTS job_region_status;
DROP FUNCTION IF EXISTS region_status_cause;
DROP VIEW IF EXISTS resource_region_inputs;
DROP VIEW IF EXISTS live_regions;
DROP VIEW IF EXISTS referenced_deployments;
DROP VIEW IF EXISTS placement_observations;
DROP FUNCTION IF EXISTS bucket_served;
DROP FUNCTION IF EXISTS resource_suspended;
DROP TABLE IF EXISTS placement_windows;
DROP TABLE IF EXISTS job_run_attempts;
DROP TABLE IF EXISTS job_runs;
DROP VIEW IF EXISTS deployments;
DROP VIEW IF EXISTS deployment_regions;
DROP TABLE IF EXISTS placements;
DROP TABLE IF EXISTS deployment_activity;

DROP TABLE IF EXISTS deployment_region_results;
DROP TABLE IF EXISTS deployment_requests;
DROP TABLE IF EXISTS builds;
DROP FUNCTION IF EXISTS notify_deployment_placement_change;
DROP FUNCTION IF EXISTS notify_deployment_change;
DROP FUNCTION IF EXISTS notify_placement_change;
DROP TYPE IF EXISTS deployment_trigger;
DROP TYPE IF EXISTS placement_status;
DROP TYPE IF EXISTS deployment_method;
DROP TYPE IF EXISTS deployment_actor_type;
DROP TABLE IF EXISTS resource_domains;
DROP TABLE IF EXISTS org_bucket_storage;
DROP TABLE IF EXISTS buckets;
DROP TABLE IF EXISTS github_deliveries;
DROP TABLE IF EXISTS github_sources;
DROP TABLE IF EXISTS github_installations;
DROP TABLE IF EXISTS secrets;
DROP TABLE IF EXISTS resource_environments;
DROP TABLE IF EXISTS service_map_boxes;
DROP TYPE IF EXISTS service_map_icon;
DROP TABLE IF EXISTS resources;
DROP TABLE IF EXISTS cluster_assertions;
DROP TABLE IF EXISTS cluster_heartbeats;
DROP TABLE IF EXISTS clusters;
DROP TABLE IF EXISTS regions;
DROP FUNCTION IF EXISTS cluster_is_eligible;
DROP FUNCTION IF EXISTS cluster_is_serving;
DROP TABLE IF EXISTS environment_keys;
DROP TABLE IF EXISTS user_preferences;
DROP TABLE IF EXISTS preview_environments;
DROP TABLE IF EXISTS environments;
DROP TYPE IF EXISTS environment_kind;
DROP TYPE IF EXISTS cluster_role;
DROP TYPE IF EXISTS domain_source;
DROP TYPE IF EXISTS build_status;
DROP TYPE IF EXISTS job_missed_reason;
DROP TYPE IF EXISTS job_run_trigger;
DROP FUNCTION IF EXISTS job_outcome_rank;
DROP FUNCTION IF EXISTS rollout_ended;
DROP TYPE IF EXISTS job_run_outcome;
DROP TYPE IF EXISTS resource_type;
DROP TYPE IF EXISTS deployment_status;
