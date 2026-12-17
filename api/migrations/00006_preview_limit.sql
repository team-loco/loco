-- +goose Up
-- An organization's override of how many preview environments each of its workspaces may have.
ALTER TABLE org_limit_overrides ADD COLUMN previews_per_workspace INT CHECK (previews_per_workspace > 0);

-- +goose Down
ALTER TABLE org_limit_overrides DROP COLUMN IF EXISTS previews_per_workspace;
