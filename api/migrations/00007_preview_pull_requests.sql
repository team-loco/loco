-- +goose Up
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
DROP INDEX IF EXISTS preview_environments_repository_idx;
