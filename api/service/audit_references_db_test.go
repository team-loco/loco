package service

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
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
    source_deleted_at = NOW(), image_deletion_started_at = NOW(), image_deleted_at = NOW()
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

	if err := events.Publish(t.Context(), f.pool); err != nil {
		t.Fatal(err)
	}
	if _, err := f.queries.ExpireAuditRecords(t.Context(), genDb.ExpireAuditRecordsParams{
		Cutoff: time.Now().Add(time.Hour), AfterSeq: 0, BatchSize: 1000,
	}); err != nil {
		t.Fatalf("audit retention: %v", err)
	}
	var left []uuid.UUID
	rows, err := f.pool.Query(t.Context(), `SELECT id FROM audit_log WHERE id = ANY($1)`,
		[]uuid.UUID{unreferenced, requested})
	if err != nil {
		t.Fatal(err)
	}
	if left, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID]); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(left, []uuid.UUID{requested}) {
		t.Fatalf("records left after retention = %v, want only the one the build references (%s)", left, requested)
	}
}

func TestAuditRetentionKeepsTheCronPauseRecord(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	if _, err := f.resources.SetCronPaused(f.ctx, &resourcev1.SetCronPausedRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Paused: true,
	}); err != nil {
		t.Fatal(err)
	}
	var paused uuid.UUID
	if err := f.pool.QueryRow(t.Context(), `SELECT cron_paused_audit_id FROM resource_environments
 WHERE resource_id = $1 AND environment_id = $2`, f.resourceID, f.envID).Scan(&paused); err != nil {
		t.Fatal(err)
	}
	unreferenced := dbtest.AuditRecord(t, f.pool, audit.BuildRequested)
	if err := events.Publish(t.Context(), f.pool); err != nil {
		t.Fatal(err)
	}
	if _, err := f.queries.ExpireAuditRecords(t.Context(), genDb.ExpireAuditRecordsParams{
		Cutoff: time.Now().Add(time.Hour), BatchSize: 1000,
	}); err != nil {
		t.Fatal(err)
	}
	var kept, expired bool
	if err := f.pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM audit_log WHERE id = $1),
 EXISTS (SELECT 1 FROM audit_log WHERE id = $2)`, paused, unreferenced).Scan(&kept, &expired); err != nil {
		t.Fatal(err)
	}
	t.Logf("after cron pause, publish and retention: pause record kept=%v, unreferenced record kept=%v", kept, expired)
	if !kept || expired {
		t.Fatalf("pause record kept = %v, unreferenced record kept = %v", kept, expired)
	}
}

func TestDeploymentActivityRequiresAnExistingCluster(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	deployment, err := f.queries.CreateDeployment(t.Context(), f.paramsFor(f.clusterID).CreateDeploymentParams)
	if err != nil {
		t.Fatal(err)
	}
	const insert = `INSERT INTO deployment_activity (deployment_id, seq, revision, at, severity, message, cluster_id)
 VALUES ($1, $2, 1, NOW(), 'info', 'synthetic activity', $3)`
	_, err = f.pool.Exec(t.Context(), insert, deployment, 1, uuid.New())
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || pgErr.Code != "23503" {
		t.Fatalf("unknown cluster insert = %v, want foreign key violation", err)
	}
	t.Logf("activity with unknown cluster: SQLSTATE %s", pgErr.Code)
	for i, cluster := range []*uuid.UUID{nil, new(f.clusterID)} {
		if _, insertErr := f.pool.Exec(t.Context(), insert, deployment, i+2, cluster); insertErr != nil {
			t.Fatal(insertErr)
		}
	}
	_, err = f.pool.Exec(t.Context(), "DELETE FROM clusters WHERE id = $1", f.clusterID)
	pgErr, ok = errors.AsType[*pgconn.PgError](err)
	if !ok || pgErr.Code != "23503" {
		t.Fatalf("delete referenced cluster = %v, want foreign key violation", err)
	}
	t.Logf("activity with existing/null cluster accepted; referenced cluster delete: SQLSTATE %s", pgErr.Code)
}
