-- +goose Up
-- A pull_request event finds the previews of its pull request across workspaces.
CREATE INDEX preview_environments_repository_idx
    ON preview_environments (lower(repository), pull_request) WHERE pull_request IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS preview_environments_repository_idx;
