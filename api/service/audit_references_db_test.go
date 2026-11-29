package service

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/limits"
)

func TestHistoryPruningKeepsTheAuditRecordsOfPrunedBuildsAndDeployments(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.setLimit(t, limits.BuildHistory, 1)
	f.setLimit(t, limits.DeploymentHistory, 1)

	build := uuid.MustParse(f.create(t, 1).GetBuildId())
	var buildRequest uuid.UUID
	if err := f.pool.QueryRow(t.Context(), `
UPDATE builds SET status = 'succeeded', image_digest = 'sha256:pruned', finished_at = NOW() - INTERVAL '6 days',
    source_deleted_at = NOW(), image_deleted_at = NOW()
WHERE id = $1 RETURNING requested_by_audit_id`, build).Scan(&buildRequest); err != nil {
		t.Fatal(err)
	}
	deployment := f.seedDeployment(t, f.clusterID, testRegion, "superseded", "5 days")
	deploymentRequest := dbtest.AuditRecord(t, f.pool, audit.DeploymentRequested)
	if _, err := f.pool.Exec(t.Context(), `UPDATE deployments SET requested_by_audit_id = $2 WHERE id = $1`,
		deployment, deploymentRequest); err != nil {
		t.Fatal(err)
	}

	f.create(t, 1)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatal(err)
	}

	if f.buildExists(t, build) || f.deploymentExists(t, deployment) {
		t.Fatal("the build and deployment past the history limits survived")
	}
	for name, id := range map[string]uuid.UUID{"build history": buildRequest, "deployment history": deploymentRequest} {
		var kept bool
		if err := f.pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM audit_log WHERE id = $1)`, id).
			Scan(&kept); err != nil {
			t.Fatal(err)
		}
		if !kept {
			t.Errorf("pruning %s deleted the audit record of a pruned row", name)
		}
	}
}

func TestAuditRetentionCannotDeleteAReferencedRecord(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	build := uuid.MustParse(f.create(t, 1).GetBuildId())
	unreferenced := dbtest.AuditRecord(t, f.pool, audit.BuildRequested)
	var requested uuid.UUID
	if err := f.pool.QueryRow(t.Context(), `SELECT requested_by_audit_id FROM builds WHERE id = $1`, build).
		Scan(&requested); err != nil {
		t.Fatal(err)
	}

	retain := func(id uuid.UUID) error {
		return pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `SET LOCAL loco.audit_retention = 'on'`); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `DELETE FROM audit_log WHERE id = $1`, id)
			return err
		})
	}
	if err := retain(unreferenced); err != nil {
		t.Fatalf("retention deleted no unreferenced record: %v", err)
	}
	err := retain(requested)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23001" {
		t.Fatalf("retention delete of the record a build references = %v, want a restrict violation", err)
	}
}
