package service

import (
	"errors"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
)

func TestClusterLifecyclePreservesIdentityAndFencesStreams(t *testing.T) {
	admin := systemAdminContext(t)
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	firstReplica := startSyncServer(t, f)
	secondReplica := startSyncServer(t, f)
	first := openSync(ctx, t, firstReplica, f.clusterID)
	select {
	case result := <-first:
		t.Fatalf("unexpected stream result: %+v", result)
	case <-time.After(100 * time.Millisecond):
	}
	second := openSync(ctx, t, secondReplica, f.otherCluster)
	select {
	case result := <-second:
		t.Fatalf("unexpected stream result: %+v", result)
	case <-time.After(100 * time.Millisecond):
	}
	for _, id := range []uuid.UUID{f.clusterID, f.otherCluster} {
		_, removeErr := manageCluster(admin, f.pool, clusterRemove, id, false)
		if !errors.Is(removeErr, ErrClusterNotPaused) {
			t.Fatalf("remove active cluster: %v", removeErr)
		}
		if _, err := manageCluster(admin, f.pool, clusterPause, id, false); err != nil {
			t.Fatal(err)
		}
		health := &agentv1.AgentHealth{KubernetesHealthy: true, ControllerHealthy: true}
		f.agentServer().
			recordCurrentHeartbeat(ctx, id, &agentv1.Heartbeat{Role: clusterv1.ClusterRole_CLUSTER_ROLE_ALL, Health: health})
		row, err := f.queries.GetClusterByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if row.IsActive {
			t.Fatal("heartbeat resumed paused cluster")
		}
		if _, err := manageCluster(admin, f.pool, clusterRemove, id, false); err != nil {
			t.Fatal(err)
		}
	}
	for _, results := range []<-chan syncResult{first, second} {
		got := nextResult(t, results)
		if connect.CodeOf(got.err) != connect.CodePermissionDenied {
			t.Fatalf("removed stream: %v", got.err)
		}
	}
	_, resumeErr := manageCluster(admin, f.pool, clusterResume, f.clusterID, false)
	if !errors.Is(resumeErr, ErrClusterRemoved) {
		t.Fatalf("resume removed: %v", resumeErr)
	}
	if _, err := manageCluster(admin, f.pool, clusterRestore, f.clusterID, false); err != nil {
		t.Fatal(err)
	}
	restored, err := f.queries.GetClusterByID(ctx, f.clusterID)
	if err != nil {
		t.Fatal(err)
	}
	if restored.IsActive || restored.LastHeartbeat != nil || restored.HealthStatus != nil {
		t.Fatalf("restore reused health or resumed: %+v", restored)
	}
	if _, err := manageCluster(admin, f.pool, clusterResume, f.clusterID, false); err != nil {
		t.Fatal(err)
	}
	reconnected := openSync(ctx, t, firstReplica, f.clusterID)
	select {
	case result := <-reconnected:
		t.Fatalf("restored reconnect failed: %+v", result)
	case <-time.After(100 * time.Millisecond):
	}
	if _, err := manageCluster(admin, f.pool, clusterPause, f.clusterID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := manageCluster(admin, f.pool, clusterRemove, f.clusterID, false); err != nil {
		t.Fatal(err)
	}
	if got := nextResult(t, reconnected); connect.CodeOf(got.err) != connect.CodePermissionDenied {
		t.Fatalf("restored stream removal: %v", got.err)
	}
	_, missingErr := manageCluster(admin, f.pool, clusterPause, uuid.New(), false)
	if !errors.Is(missingErr, ErrClusterNotFound) {
		t.Fatalf("missing cluster: %v", missingErr)
	}
}

func TestClusterRemovalRefusesWorkloadsAndForceReportsThem(t *testing.T) {
	admin := systemAdminContext(t)
	t.Parallel()
	f := newBuildFixture(t)
	ctx := t.Context()
	buildID := uuid.MustParse(f.create(t, 10).GetBuildId())
	if _, err := f.deploy(ctx, staticSpec); err != nil {
		t.Fatal(err)
	}
	if _, err := manageCluster(admin, f.pool, clusterPause, f.clusterID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.deploy(ctx, staticSpec); !errors.Is(err, ErrClusterNotAssignable) {
		t.Fatalf("deploy while paused: %v", err)
	}
	if _, err := f.server.queueBuild(f.ctx, f.pool, buildID, f.resourceID); err != nil {
		t.Fatalf("queue build while paused: %v", err)
	}
	if build := f.row(t, buildID.String()); build.ClusterID == nil || *build.ClusterID != f.otherCluster {
		t.Fatalf("build queued while paused is on cluster %v, want %s", build.ClusterID, f.otherCluster)
	}
	result, err := manageCluster(admin, f.pool, clusterRemove, f.clusterID, false)
	if !errors.Is(err, ErrClusterHasWorkloads) || len(result.Workloads) != 2 {
		t.Fatalf("normal removal: %v workloads %+v", err, result.Workloads)
	}
	result, err = manageCluster(admin, f.pool, clusterRemove, f.clusterID, true)
	if err != nil || len(result.Workloads) != 2 {
		t.Fatalf("force removal: %v workloads %+v", err, result.Workloads)
	}
	if _, err := f.deploy(ctx, staticSpec); !errors.Is(err, ErrClusterNotAssignable) {
		t.Fatalf("deploy while removed: %v", err)
	}
	var rows int
	if err := f.pool.QueryRow(ctx, "SELECT count(*) FROM deployment_regions WHERE cluster_id = $1", f.clusterID).
		Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("deployment history changed: %d", rows)
	}
}

func TestPauseWaitsForAnInFlightAssignment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	qtx := genDb.New(tx)
	if lockErr := lockAssignableCluster(ctx, qtx, f.clusterID, false, testPlatform); lockErr != nil {
		t.Fatal(lockErr)
	}
	result := make(chan error, 1)
	go func() {
		_, pauseErr := manageCluster(systemAdminContext(t), f.pool, clusterPause, f.clusterID, false)
		result <- pauseErr
	}()
	select {
	case pauseErr := <-result:
		t.Fatalf("pause passed an in-flight assignment: %v", pauseErr)
	case <-time.After(100 * time.Millisecond):
	}
	if commitErr := tx.Commit(ctx); commitErr != nil {
		t.Fatal(commitErr)
	}
	select {
	case pauseErr := <-result:
		if pauseErr != nil {
			t.Fatal(pauseErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pause remained blocked")
	}
	tx, err = f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockAssignableCluster(
		ctx,
		genDb.New(tx),
		f.clusterID,
		false,
		testPlatform,
	); !errors.Is(
		err,
		ErrClusterNotAssignable,
	) {
		t.Fatalf("assignment after pause: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatal(err)
	}
}
