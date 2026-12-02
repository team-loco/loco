package service

import (
	"testing"
	"time"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func TestDeploymentTimestampsFollowClusterReports(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	id, err := f.deploy(ctx, staticSpec)
	if err != nil {
		t.Fatal(err)
	}
	read := func() genDb.Deployment {
		t.Helper()
		row, readErr := f.queries.GetDeploymentByID(ctx, id)
		if readErr != nil {
			t.Fatal(readErr)
		}
		return row
	}
	p := f.placement(t, f.clusterID)
	server := f.agentServer()
	report := &agentv1.PlacementStatus{PlacementId: p.ID.String(), ObservedRevision: p.DesiredRevision}
	server.recordStatus(ctx, f.clusterID, 0, report)
	if got := read(); got.StartedAt != nil || got.CompletedAt != nil {
		t.Fatalf("deploying timestamps=%+v", got)
	}
	report.Available = true
	report.Healthy = true
	report.Deployed = true
	server.recordStatus(ctx, f.clusterID, 0, report)
	running := read()
	if running.StartedAt == nil || running.StartedAt.Before(running.CreatedAt) {
		t.Fatalf("running start=%v", running.StartedAt)
	}
	report.Available = false
	report.Healthy = false
	report.Stopped = deployTimedOut()
	server.recordStatus(ctx, f.clusterID, 0, report)
	failed := read()
	if failed.CompletedAt == nil || !failed.StartedAt.Equal(*running.StartedAt) {
		t.Fatalf("failed timestamps=%+v", failed)
	}
	server.recordStatus(ctx, f.clusterID, 0, report)
	if got := read(); !got.CompletedAt.Equal(*failed.CompletedAt) {
		t.Fatal("replay changed completion time")
	}
	report.Available = true
	report.Healthy = true
	report.Deployed = true
	report.Stopped = nil
	server.recordStatus(ctx, f.clusterID, 0, report)
	if got := read(); got.CompletedAt != nil || !got.StartedAt.Equal(*running.StartedAt) {
		t.Fatalf("recovered timestamps=%+v", got)
	}
	beforeRestart := read()
	if _, err := f.queries.RestartResourcePlacements(
		ctx,
		genDb.RestartResourcePlacementsParams{ResourceID: f.resourceID, EnvironmentID: f.envID},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := finishDeploymentTransition(ctx, f.queries, beforeRestart); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.Status != genDb.DeploymentStatusDeploying {
		t.Fatalf("restart=%s", got.Status)
	}
	p = f.placement(t, f.clusterID)
	report.ObservedRevision = p.DesiredRevision
	report.Available = false
	report.Healthy = false
	server.recordStatus(ctx, f.clusterID, 0, report)
	if got := read(); got.Status != genDb.DeploymentStatusDeploying {
		t.Fatalf("waiting restart=%s", got.Status)
	}
	report.Available = true
	report.Healthy = true
	report.Deployed = true
	server.recordStatus(ctx, f.clusterID, 0, report)
	if got := read(); got.Status != genDb.DeploymentStatusRunning || !got.StartedAt.Equal(*running.StartedAt) {
		t.Fatalf("restarted=%+v", got)
	}
}

func TestReplacingDeploymentsFinalizesTimestamps(t *testing.T) {
	t.Parallel()
	for _, status := range []genDb.DeploymentStatus{
		genDb.DeploymentStatusBuilding,
		genDb.DeploymentStatusDeploying,
		genDb.DeploymentStatusRunning,
		genDb.DeploymentStatusFailed,
	} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()
			f := newDeployFixture(t)
			ctx := t.Context()
			previous, err := f.deploy(ctx, staticSpec)
			if err != nil {
				t.Fatal(err)
			}
			var started, completed *time.Time
			prior := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
			if status == genDb.DeploymentStatusRunning || status == genDb.DeploymentStatusFailed {
				started = &prior
			}
			if status == genDb.DeploymentStatusFailed {
				completed = &prior
			}
			placementStatus := map[genDb.DeploymentStatus]genDb.PlacementStatus{
				genDb.DeploymentStatusBuilding:  genDb.PlacementStatusPending,
				genDb.DeploymentStatusDeploying: genDb.PlacementStatusDeploying,
				genDb.DeploymentStatusRunning:   genDb.PlacementStatusRunning,
				genDb.DeploymentStatusFailed:    genDb.PlacementStatusFailed,
			}[status]
			if _, err = f.pool.Exec(
				ctx,
				"UPDATE deployment_requests SET started_at=$2, completed_at=$3 WHERE id=$1",
				previous, started, completed,
			); err != nil {
				t.Fatal(err)
			}
			if _, err = f.pool.Exec(
				ctx,
				"UPDATE placements SET status=$2, started_at=$3, completed_at=$4 WHERE deployment_id=$1",
				previous, placementStatus, started, completed,
			); err != nil {
				t.Fatal(err)
			}
			if _, err = f.deploy(ctx, staticSpec); err != nil {
				t.Fatal(err)
			}
			if status == genDb.DeploymentStatusRunning {
				old, readErr := f.queries.GetDeploymentByID(ctx, previous)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if old.Status != status || old.CompletedAt != nil {
					t.Fatalf("still-serving deployment = %+v", old)
				}
				f.finishRollouts(t)
			}
			old, err := f.queries.GetDeploymentByID(ctx, previous)
			if err != nil {
				t.Fatal(err)
			}
			want := genDb.DeploymentStatusCanceled
			if status == genDb.DeploymentStatusRunning {
				want = genDb.DeploymentStatusSuperseded
			}
			if status == genDb.DeploymentStatusFailed {
				want = status
			}
			if old.Status != want || old.CompletedAt == nil {
				t.Fatalf("finalized deployment = %+v, want %s with completion time", old, want)
			}
			if completed != nil && !old.CompletedAt.Equal(*completed) {
				t.Fatalf("completion = %v, want preserved %v", old.CompletedAt, completed)
			}
		})
	}
}

func TestMetadataRewriteKeepsTheRegionsFinishTime(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	created, err := createTestDeployment(t, f, sameRegionSpec)
	if err != nil {
		t.Fatal(err)
	}
	p := f.placement(t, f.clusterID)
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, &agentv1.PlacementStatus{
		PlacementId:      p.ID.String(),
		DeploymentId:     created.GetDeploymentId(),
		ObservedRevision: p.DesiredRevision,
		Stopped:          deployTimedOut(),
	})
	before := f.getDeployment(t, created.GetDeploymentId()).GetPlacements()[0]
	if before.GetCompletedAt() == nil {
		t.Fatal("failed region has no finish time")
	}
	if err := updateKeys(t, f, &resourcev1.UpdateResourceRequest{Slug: new(testNewSlug)}); err != nil {
		t.Fatal(err)
	}
	after := f.getDeployment(t, created.GetDeploymentId()).GetPlacements()[0]
	if after.GetCompletedAt() == nil || !after.GetCompletedAt().AsTime().Equal(before.GetCompletedAt().AsTime()) {
		t.Fatalf(
			"metadata edit changed finish time: before=%v after=%v",
			before.GetCompletedAt(),
			after.GetCompletedAt(),
		)
	}
}

func TestReplacingAStartedDeploymentDuringRestartSupersedesIt(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	first, err := createTestDeployment(t, f, sameRegionSpec)
	if err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	if err := restartResource(t, f, f.envID, "", genDb.ScopeWrite); err != nil {
		t.Fatal(err)
	}
	if _, err := deployService(t, f, imageService()); err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	previous := f.getDeployment(t, first.GetDeploymentId())
	if previous.GetStatus() != deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_SUPERSEDED {
		t.Fatalf("restarted predecessor = %v", previous)
	}
	if previous.GetCompletedAt() == nil {
		t.Fatal("superseded deployment has no finish time")
	}
}

func TestPruningAReplacementKeepsTheEarlierRegionsFinishTime(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.addRegionCluster(t)
	seedDeployment(t, f, domainsTwoRegionSpec)
	first, err := deployRequest(t, f, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
		Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: imageService()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	replaceEast := func() string {
		t.Helper()
		next, err := deployRequest(
			t,
			f,
			&deploymentv1.CreateDeploymentRequest{
				ResourceId:    f.resourceID.String(),
				EnvironmentId: f.envID.String(),
				Spec: &deploymentv1.DeploymentSpec{
					Spec: &deploymentv1.DeploymentSpec_Service{Service: imageService()},
				},
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		f.reportPlacement(t, f.placement(t, f.clusterID), true)
		return next.GetDeploymentId()
	}
	middle := replaceEast()
	finish := f.getDeployment(t, first.GetDeploymentId()).GetPlacements()[0].GetCompletedAt()
	if finish == nil {
		t.Fatal("replaced region has no finish time")
	}
	replaceEast()
	if _, err := f.queries.PruneDeploymentHistory(
		t.Context(),
		genDb.PruneDeploymentHistoryParams{ResourceID: f.resourceID, EnvironmentID: f.envID, Keep: 1},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := f.queries.GetDeploymentByID(t.Context(), uuid.MustParse(middle)); err == nil {
		t.Fatal("middle deployment was not pruned")
	}
	after := f.getDeployment(t, first.GetDeploymentId()).GetPlacements()[0].GetCompletedAt()
	if after == nil || !after.AsTime().Equal(finish.AsTime()) {
		t.Fatalf("pruning changed regional finish: before=%v after=%v", finish, after)
	}
}
