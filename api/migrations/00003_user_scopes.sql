-- +goose Up
CREATE TYPE entity_type AS ENUM ('system', 'organization', 'workspace', 'resource', 'user');

CREATE TABLE user_scopes (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    scope TEXT NOT NULL, -- e.g. 'read', 'write', 'admin'
    entity_type entity_type NOT NULL,
    entity_id UUID NOT NULL, -- e.g. organization_id or workspace_id
    organization_ref UUID GENERATED ALWAYS AS (
        CASE WHEN entity_type = 'organization' THEN entity_id END
    ) STORED REFERENCES organizations(id) ON DELETE CASCADE,
    workspace_ref UUID GENERATED ALWAYS AS (
        CASE WHEN entity_type = 'workspace' THEN entity_id END
    ) STORED REFERENCES workspaces(id) ON DELETE CASCADE,
    resource_ref UUID GENERATED ALWAYS AS (
        CASE WHEN entity_type = 'resource' THEN entity_id END
    ) STORED REFERENCES resources(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (user_id, scope, entity_type, entity_id)
);

-- what scopes does user x have on entity y?
CREATE INDEX user_scopes_user_entity_idx ON user_scopes (user_id, entity_type, entity_id);

-- what users have scope z on entity y?
CREATE INDEX user_scopes_entity_scope_idx ON user_scopes (entity_type, entity_id, scope);
CREATE INDEX user_scopes_organization_idx ON user_scopes (organization_ref) WHERE organization_ref IS NOT NULL;
CREATE INDEX user_scopes_workspace_idx ON user_scopes (workspace_ref) WHERE workspace_ref IS NOT NULL;
CREATE INDEX user_scopes_resource_idx ON user_scopes (resource_ref) WHERE resource_ref IS NOT NULL;

CREATE TYPE system_role AS ENUM ('read', 'admin');

-- One row per email in LOCO_SYSTEM_ADMINS or LOCO_SYSTEM_READERS. The first verified sign-in with
-- the email claims the row and its role; after that the role belongs to user_id, not to the email.
-- claimed_at stays set when that user is deleted, so the entry never reopens for a new holder
-- of the address; only removing the email from the list and adding it back opens a new claim.
CREATE TABLE system_role_claims (
    email TEXT PRIMARY KEY,
    role system_role NOT NULL,
    user_id UUID UNIQUE REFERENCES users(id) ON DELETE SET NULL,
    claimed_at TIMESTAMPTZ
);

-- One row per installation role granted through SystemRoleService.GrantSystemRole.
CREATE TABLE system_role_grants (
    user_id UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    role system_role NOT NULL
);

-- One row per break-glass elevation. A system role reaches an organization's data only while its
-- holder has an elevation whose ends_at is still ahead; ending one early moves ends_at to the end.
CREATE TABLE system_elevations (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    reason TEXT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ends_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT system_elevations_ends_after_start CHECK (ends_at > started_at)
);

CREATE INDEX system_elevations_user_ends_idx ON system_elevations (user_id, ends_at DESC);

-- The organizations an elevation reached. Its first reach into an organization writes that
-- organization's org.operator_accessed audit record; later reaches find the row and write nothing.
-- org_id has no foreign key: a reach is recorded in its own transaction while the request may hold
-- the organization's row lock, which the key's share lock would wait on.
CREATE TABLE system_elevation_reaches (
    elevation_id UUID NOT NULL REFERENCES system_elevations(id) ON DELETE CASCADE,
    org_id UUID NOT NULL,
    PRIMARY KEY (elevation_id, org_id)
);

-- session tokens: ephemeral, unlogged, scopes always resolved live from user_scopes
-- token format: loco_s_<base64url(32 random bytes)>  access token
--               loco_r_<base64url(32 random bytes)>  refresh token
-- stored as sha256(full_token_string), never the raw token
CREATE TYPE session_kind AS ENUM ('cli', 'web');

CREATE UNLOGGED TABLE session_tokens (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    access_token_hash TEXT NOT NULL UNIQUE,
    refresh_token_hash TEXT NOT NULL UNIQUE,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind session_kind NOT NULL DEFAULT 'cli',
    access_expires_at TIMESTAMPTZ NOT NULL,
    refresh_expires_at TIMESTAMPTZ NOT NULL,
    last_used_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ip_address INET,
    user_agent TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX session_tokens_user_idx ON session_tokens (user_id);
CREATE INDEX session_tokens_access_expires_idx ON session_tokens (access_expires_at);
-- VendingMachine.Cleanup uses refresh expiry to determine if a session is fully dead
CREATE INDEX session_tokens_refresh_expires_idx ON session_tokens (refresh_expires_at);

-- Retain consumed refresh hashes until their original expiry to detect reuse.
CREATE UNLOGGED TABLE used_session_refresh_tokens (
    token_hash TEXT PRIMARY KEY,
    session_id UUID NOT NULL REFERENCES session_tokens(id) ON DELETE CASCADE,
    expires_at TIMESTAMPTZ NOT NULL,
    used_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX used_session_refresh_tokens_session_idx ON used_session_refresh_tokens (session_id);
CREATE INDEX used_session_refresh_tokens_expiry_idx ON used_session_refresh_tokens (expires_at);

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

-- api tokens: logged, durable, scopes stored at creation
-- personal tokens are bounded by the user's live user_scopes; organization, workspace and resource tokens keep their stored scopes
-- token format: loco_k_<base64url(32 random bytes)>
-- stored as sha256(full_token_string), never the raw token
CREATE TABLE api_tokens (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    token_hash TEXT NOT NULL UNIQUE,
    display_suffix TEXT NOT NULL,
    name TEXT NOT NULL,
    entity_type entity_type NOT NULL,
    entity_id UUID NOT NULL,
    scopes JSONB NOT NULL,
    personal_user_id UUID GENERATED ALWAYS AS (
        CASE WHEN entity_type = 'user' THEN entity_id END
    ) STORED REFERENCES users(id) ON DELETE CASCADE,
    organization_ref UUID GENERATED ALWAYS AS (
        CASE WHEN entity_type = 'organization' THEN entity_id END
    ) STORED REFERENCES organizations(id) ON DELETE CASCADE,
    workspace_ref UUID GENERATED ALWAYS AS (
        CASE WHEN entity_type = 'workspace' THEN entity_id END
    ) STORED REFERENCES workspaces(id) ON DELETE CASCADE,
    resource_ref UUID GENERATED ALWAYS AS (
        CASE WHEN entity_type = 'resource' THEN entity_id END
    ) STORED REFERENCES resources(id) ON DELETE CASCADE,
    created_by UUID REFERENCES users (id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    last_used_at TIMESTAMPTZ,
    UNIQUE (name, entity_type, entity_id)
);

CREATE INDEX api_tokens_entity_idx ON api_tokens (entity_type, entity_id);
CREATE INDEX api_tokens_personal_user_idx ON api_tokens (personal_user_id) WHERE personal_user_id IS NOT NULL;
CREATE INDEX api_tokens_organization_idx ON api_tokens (organization_ref) WHERE organization_ref IS NOT NULL;
CREATE INDEX api_tokens_workspace_idx ON api_tokens (workspace_ref) WHERE workspace_ref IS NOT NULL;
CREATE INDEX api_tokens_resource_idx ON api_tokens (resource_ref) WHERE resource_ref IS NOT NULL;
CREATE INDEX api_tokens_expires_idx ON api_tokens (expires_at);
CREATE INDEX api_tokens_created_by_idx ON api_tokens (created_by);

CREATE TYPE org_role AS ENUM ('admin', 'member');

CREATE TABLE invitations (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    org_id UUID NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    email TEXT NOT NULL,
    role org_role NOT NULL,
    invited_by UUID NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    claimed_by UUID,
    claimed_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ
);

CREATE UNIQUE INDEX invitations_open_idx ON invitations (org_id, lower(email)) WHERE claimed_at IS NULL AND revoked_at IS NULL;
CREATE INDEX invitations_email_open_idx ON invitations (lower(email)) WHERE claimed_at IS NULL AND revoked_at IS NULL;

CREATE INDEX invitations_org_idx ON invitations (org_id);
CREATE INDEX invitations_invited_by_idx ON invitations (invited_by);
CREATE INDEX invitations_claimed_by_idx ON invitations (claimed_by);

-- Short-lived sign-in state shared by every API replica: web login state, CLI codes and device codes.
-- Unlogged: a crash empties it, and the sign-ins in progress start again.
CREATE UNLOGGED TABLE auth_states (
    key TEXT PRIMARY KEY,
    value BYTEA NOT NULL,
    -- When a caller who had not signed in started this sign-in, shared by every entry of that sign-in;
    -- NULL for every other entry.
    started_at TIMESTAMPTZ,
    expires_at TIMESTAMPTZ NOT NULL
);

CREATE INDEX auth_states_expires_at_idx ON auth_states (expires_at);

CREATE INDEX auth_states_started_at_idx ON auth_states (started_at) WHERE started_at IS NOT NULL;

-- +goose Down
DROP TABLE IF EXISTS auth_states;
DROP TABLE IF EXISTS invitations;
DROP TYPE IF EXISTS org_role;
DROP TABLE IF EXISTS api_tokens;
DROP TABLE IF EXISTS user_preferences;
DROP TABLE IF EXISTS used_session_refresh_tokens;
DROP TABLE IF EXISTS session_tokens;
DROP TYPE IF EXISTS session_kind;
DROP TABLE IF EXISTS system_elevation_reaches;
DROP TABLE IF EXISTS system_elevations;
DROP TABLE IF EXISTS system_role_grants;
DROP TABLE IF EXISTS system_role_claims;
DROP TYPE IF EXISTS system_role;
DROP TABLE IF EXISTS user_scopes;
DROP TYPE IF EXISTS entity_type;
