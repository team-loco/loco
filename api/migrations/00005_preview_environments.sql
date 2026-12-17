-- +goose Up
-- A preview environment is a copy of a base environment, built from one git ref and deleted when
-- it expires or its pull request closes. Every other environment is standard.
CREATE TYPE environment_kind AS ENUM ('standard', 'preview');

ALTER TABLE environments ADD COLUMN kind environment_kind NOT NULL DEFAULT 'standard';

CREATE TYPE preview_status AS ENUM ('pending', 'building', 'deploying', 'ready', 'failed');

CREATE TABLE preview_environments (
    environment_id UUID PRIMARY KEY REFERENCES environments (id) ON DELETE CASCADE,
    workspace_id UUID NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    -- the standard environment the preview copies; it cannot be deleted while previews copy it
    base_environment_id UUID NOT NULL REFERENCES environments (id),
    -- owner/name of the GitHub repository a pull request preview builds, empty for one made from the
    -- CLI; git_ref is the branch or tag it deploys
    repository TEXT NOT NULL,
    git_ref TEXT NOT NULL,
    -- the commit the preview last built; empty until its first build starts
    head_sha TEXT NOT NULL DEFAULT '',
    -- the pull request the preview belongs to; NULL for a preview created from a branch
    pull_request INT,
    status preview_status NOT NULL DEFAULT 'pending',
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX preview_environments_pull_request_idx
    ON preview_environments (workspace_id, repository, pull_request) WHERE pull_request IS NOT NULL;

CREATE INDEX preview_environments_workspace_idx ON preview_environments (workspace_id);

CREATE INDEX preview_environments_base_idx ON preview_environments (base_environment_id);

CREATE INDEX preview_environments_expires_at_idx ON preview_environments (expires_at);

-- +goose Down
DROP TABLE IF EXISTS preview_environments;
DROP TYPE IF EXISTS preview_status;
ALTER TABLE environments DROP COLUMN IF EXISTS kind;
DROP TYPE IF EXISTS environment_kind;
