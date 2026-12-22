-- +goose Up
-- A preview environment is a copy of a base environment, built from one git ref and deleted when
-- it expires or its pull request closes. Every other environment is standard.
CREATE TYPE environment_kind AS ENUM ('standard', 'preview');

ALTER TABLE environments ADD COLUMN kind environment_kind NOT NULL DEFAULT 'standard';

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

-- The unfinished builds an environment's deploys started, which its teardown cancels.
CREATE INDEX builds_origin_environment_active_idx ON builds (origin_environment_id)
    WHERE status IN ('awaiting_upload', 'queued', 'running');

-- An organization's override of how many preview environments each of its workspaces may have.
ALTER TABLE org_limit_overrides ADD COLUMN previews_per_workspace INT CHECK (previews_per_workspace > 0);

-- A pull_request event finds the previews of its pull request across workspaces.
CREATE INDEX preview_environments_repository_idx
    ON preview_environments (lower(repository), pull_request) WHERE pull_request IS NOT NULL;

-- A push or pull_request event finds the sources building from its repository through the
-- installation; the index also serves the installation's foreign key.
CREATE INDEX github_sources_repository_idx ON github_sources (installation_id, lower(repository));
DROP INDEX idx_github_sources_installation;

-- +goose Down
CREATE INDEX idx_github_sources_installation ON github_sources (installation_id);
DROP INDEX IF EXISTS github_sources_repository_idx;
ALTER TABLE org_limit_overrides DROP COLUMN IF EXISTS previews_per_workspace;
DROP TABLE IF EXISTS preview_environments;
DROP INDEX IF EXISTS builds_origin_environment_active_idx;
ALTER TABLE environments DROP COLUMN IF EXISTS kind;
DROP TYPE IF EXISTS environment_kind;
