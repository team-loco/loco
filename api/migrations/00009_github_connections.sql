-- +goose Up
-- A row connects one organization to a GitHub App installation, and several organizations can
-- connect the same installation. A source names its own organization's connection, so moving or
-- removing one organization's connection reaches only that organization's sources.
ALTER TABLE github_sources ADD COLUMN org_id UUID;
UPDATE github_sources s SET org_id = i.org_id FROM github_installations i WHERE i.id = s.installation_id;
ALTER TABLE github_sources ALTER COLUMN org_id SET NOT NULL;
ALTER TABLE github_sources DROP CONSTRAINT github_sources_installation_id_fkey;

ALTER TABLE github_installations DROP CONSTRAINT github_installations_pkey;
ALTER TABLE github_installations ADD PRIMARY KEY (id, org_id);

ALTER TABLE github_sources ADD CONSTRAINT github_sources_connection_fkey
    FOREIGN KEY (org_id, installation_id) REFERENCES github_installations (org_id, id)
    ON UPDATE CASCADE ON DELETE CASCADE;
CREATE INDEX github_sources_connection_idx ON github_sources (org_id, installation_id);

-- +goose Down
-- Fails while several organizations connect one installation.
ALTER TABLE github_sources DROP CONSTRAINT github_sources_connection_fkey;
DROP INDEX github_sources_connection_idx;
ALTER TABLE github_installations DROP CONSTRAINT github_installations_pkey;
ALTER TABLE github_installations ADD PRIMARY KEY (id);
ALTER TABLE github_sources ADD CONSTRAINT github_sources_installation_id_fkey
    FOREIGN KEY (installation_id) REFERENCES github_installations (id) ON UPDATE CASCADE ON DELETE CASCADE;
ALTER TABLE github_sources DROP COLUMN org_id;
