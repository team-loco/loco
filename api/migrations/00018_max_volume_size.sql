-- +goose Up
ALTER TABLE org_limit_overrides ADD COLUMN max_volume_size_gib INT CHECK (max_volume_size_gib > 0);

-- +goose Down
ALTER TABLE org_limit_overrides DROP COLUMN max_volume_size_gib;
