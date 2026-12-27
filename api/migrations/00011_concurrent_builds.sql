-- +goose Up
-- An organization's override of how many of its builds may run at once.
ALTER TABLE org_limit_overrides ADD COLUMN concurrent_builds_per_org INT CHECK (concurrent_builds_per_org > 0);

-- A resource's unfinished builds, which the limit counts for each resource of the organization.
CREATE INDEX builds_active_resource_idx ON builds (resource_id) WHERE status IN ('queued', 'running');

-- The builds waiting for a cluster, in the order they start.
CREATE INDEX builds_waiting_idx ON builds (created_at, id) WHERE status = 'queued' AND cluster_id IS NULL;

-- +goose Down
DROP INDEX IF EXISTS builds_waiting_idx;
DROP INDEX IF EXISTS builds_active_resource_idx;
ALTER TABLE org_limit_overrides DROP COLUMN IF EXISTS concurrent_builds_per_org;
