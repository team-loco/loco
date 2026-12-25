package migrations_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/migrations"
)

func TestGitHubConnectionsKeepsExistingSources(t *testing.T) {
	const connections = 9
	pool := dbtest.NewPool(t)
	db := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Errorf("close the migration connection: %v", closeErr)
		}
	})
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = provider.DownTo(t.Context(), connections-1); err != nil {
		t.Fatalf("migrate down: %v", err)
	}
	var orgID, resourceID uuid.UUID
	if err = pool.QueryRow(t.Context(), `
		WITH u AS (INSERT INTO users (email) VALUES ('owner@example.com') RETURNING id),
		org AS (INSERT INTO organizations (name, created_by) SELECT 'acme', id FROM u RETURNING id),
		ws AS (INSERT INTO workspaces (org_id, name, created_by) SELECT org.id, 'ws', u.id FROM org, u RETURNING id),
		env AS (INSERT INTO environments (workspace_id, slug, name, created_by)
			SELECT ws.id, 'production', 'production', u.id FROM ws, u RETURNING id),
		res AS (INSERT INTO resources (workspace_id, slug, name, type, description, created_by)
			SELECT ws.id, 'web', 'web', 'service', '', u.id FROM ws, u RETURNING id),
		re AS (INSERT INTO resource_environments (resource_id, environment_id, workspace_id, spec, spec_version)
			SELECT res.id, env.id, ws.id, '{}', 1 FROM res, env, ws RETURNING resource_id, environment_id),
		i AS (INSERT INTO github_installations (id, org_id, account_login) SELECT 7, id, 'acme' FROM org RETURNING id)
		INSERT INTO github_sources (resource_id, environment_id, installation_id, repository, branch, folder)
		SELECT re.resource_id, re.environment_id, i.id, 'acme/web', 'main', '.' FROM re, i
		RETURNING resource_id, (SELECT id FROM org)`).Scan(&resourceID, &orgID); err != nil {
		t.Fatalf("seed a source: %v", err)
	}

	if _, err = provider.UpTo(t.Context(), connections); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	var sourceOrg uuid.UUID
	var installation int64
	if err = pool.QueryRow(t.Context(),
		"SELECT org_id, installation_id FROM github_sources WHERE resource_id = $1", resourceID,
	).Scan(&sourceOrg, &installation); err != nil {
		t.Fatalf("read the source: %v", err)
	}
	if sourceOrg != orgID || installation != 7 {
		t.Fatalf("source reads through (%s, %d), want (%s, 7)", sourceOrg, installation, orgID)
	}
}
