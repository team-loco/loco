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
		f.reportReady(t, f.placement(t, f.clusterID))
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

func TestARolloutStoppedBeforeItIsReadyFailsAndRecordsWhenItEnded(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	id := f.deployAs(t, genDb.DeploymentActorTypeUser, f.userID)
	f.reportStatus(t, stoppedReport())
	stopped := f.getDeployment(t, id.String())
	if stopped.GetStatus() != deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_FAILED ||
		stopped.GetStartedAt() != nil || stopped.GetCompletedAt() == nil {
		t.Fatalf("stopped rollout = status %s started %v completed %v",
			stopped.GetStatus(), stopped.GetStartedAt(), stopped.GetCompletedAt())
	}
	if region := stopped.GetPlacements()[0]; region.GetCompletedAt() == nil {
		t.Fatalf("stopped region has no end time: %v", region)
	}

	if err := restartResource(t, f, f.envID, "", genDb.ScopeWrite); err != nil {
		t.Fatal(err)
	}
	restarted := f.getDeployment(t, id.String())
	if restarted.GetCompletedAt() != nil || restarted.GetPlacements()[0].GetCompletedAt() != nil {
		t.Fatalf("restarted rollout keeps an end time: %v", restarted)
	}
	f.reportStatus(t, &agentv1.PlacementStatus{Available: true, Healthy: true, Deployed: true})
	if got := f.getDeployment(t, id.String()); got.GetStartedAt() == nil || got.GetCompletedAt() != nil {
		t.Fatalf("recovered rollout = started %v completed %v", got.GetStartedAt(), got.GetCompletedAt())
	}
}

func TestADeploymentOutOfRestartsAfterItWasReadyIsDegradedWithNoEndTime(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	id := f.deployAs(t, genDb.DeploymentActorTypeUser, f.userID)
	f.reportStatus(t, &agentv1.PlacementStatus{Available: true, Healthy: true, Deployed: true})
	ready := f.getDeployment(t, id.String()).GetStartedAt()
	if ready == nil {
		t.Fatal("ready deployment has no ready time")
	}
	f.reportStatus(t, &agentv1.PlacementStatus{Available: true, Problem: stoppedReport().GetProblem()})
	degraded := f.getDeployment(t, id.String())
	if degraded.GetStatus() != deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_DEGRADED ||
		!degraded.GetStartedAt().AsTime().Equal(ready.AsTime()) || degraded.GetCompletedAt() != nil ||
		degraded.GetPlacements()[0].GetCompletedAt() != nil {
		t.Fatalf("degraded deployment = status %s started %v completed %v region completed %v",
			degraded.GetStatus(), degraded.GetStartedAt(), degraded.GetCompletedAt(),
			degraded.GetPlacements()[0].GetCompletedAt())
	}
}

func TestAReplacedStoppedRolloutStaysFailedWithItsStopTime(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	id := f.deployAs(t, genDb.DeploymentActorTypeUser, f.userID)
	f.reportStatus(t, stoppedReport())
	stoppedAt := f.getDeployment(t, id.String()).GetCompletedAt()
	if stoppedAt == nil {
		t.Fatal("stopped rollout has no end time")
	}
	f.deployAs(t, genDb.DeploymentActorTypeUser, f.userID)
	got := f.getDeployment(t, id.String())
	if got.GetStatus() != deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_FAILED ||
		got.GetPlacements()[0].GetStatus() != deploymentv1.PlacementStatus_PLACEMENT_STATUS_FAILED {
		t.Fatalf("replaced stopped rollout = status %s region %s, want failed",
			got.GetStatus(), got.GetPlacements()[0].GetStatus())
	}
	if !got.GetCompletedAt().AsTime().Equal(stoppedAt.AsTime()) {
		t.Fatalf("replaced rollout's end time = %v, want the stop at %v", got.GetCompletedAt(), stoppedAt)
	}
}

func TestAReplacedDegradedDeploymentIsSuperseded(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	id := f.deployAs(t, genDb.DeploymentActorTypeUser, f.userID)
	f.reportStatus(t, &agentv1.PlacementStatus{Available: true, Healthy: true, Deployed: true})
	f.reportStatus(t, &agentv1.PlacementStatus{Available: true, Problem: stoppedReport().GetProblem()})
	if got := f.deploymentStatus(t, id); got != genDb.DeploymentStatusDegraded {
		t.Fatalf("deployment = %s, want degraded", got)
	}
	f.deployAs(t, genDb.DeploymentActorTypeUser, f.userID)
	f.reportStatus(t, &agentv1.PlacementStatus{Available: true, Healthy: true, Deployed: true})
	if got := f.deploymentStatus(t, id); got != genDb.DeploymentStatusSuperseded {
		t.Fatalf("replaced deployment = %s, want superseded", got)
	}
}

// twoRegionDeployment deploys to the fixture's region and a second one, and returns the
// deployment and the second region's cluster.
func twoRegionDeployment(t *testing.T, f *deployFixture) (string, uuid.UUID) {
	t.Helper()
	f.addRegionCluster(t)
	seedDeployment(t, f, domainsTwoRegionSpec)
	created, err := deployRequest(t, f, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
		Regions: []string{testRegion, statusSecondRegion},
		Spec:    &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: imageService()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var second uuid.UUID
	if err := f.pool.QueryRow(t.Context(), `SELECT cluster_id FROM placements WHERE cluster_id <> $1`,
		f.clusterID).Scan(&second); err != nil {
		t.Fatal(err)
	}
	return created.GetDeploymentId(), second
}

// reportTo sends report for the current revision of the placement on the cluster.
func (f *deployFixture) reportTo(t *testing.T, clusterID uuid.UUID, report *agentv1.PlacementStatus) {
	t.Helper()
	p := f.placement(t, clusterID)
	report.PlacementId = p.ID.String()
	report.ObservedRevision = p.DesiredRevision
	f.agentServer().recordStatus(t.Context(), clusterID, 0, report)
}

func TestRegionsStoppedBeforeTheyAreReadyEndTheRolloutAtTheFirstStop(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	id, second := twoRegionDeployment(t, f)
	f.reportTo(t, f.clusterID, stoppedReport())
	first := f.getDeployment(t, id)
	if first.GetStatus() != deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_FAILED || first.GetCompletedAt() == nil {
		t.Fatalf("deployment with one stopped region = status %s completed %v",
			first.GetStatus(), first.GetCompletedAt())
	}
	f.reportTo(t, second, stoppedReport())
	if got := f.getDeployment(t, id).GetCompletedAt(); !got.AsTime().Equal(first.GetCompletedAt().AsTime()) {
		t.Fatalf("second region's stop moved the end time from %v to %v", first.GetCompletedAt(), got)
	}
}

func TestARegionOutOfRestartsAfterItWasReadyLeavesTheRolloutOpen(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	id, _ := twoRegionDeployment(t, f)
	f.reportTo(t, f.clusterID, &agentv1.PlacementStatus{Available: true, Healthy: true, Deployed: true})
	f.reportTo(t, f.clusterID, &agentv1.PlacementStatus{Available: true, Problem: stoppedReport().GetProblem()})
	got := f.getDeployment(t, id)
	var region *deploymentv1.DeploymentPlacement
	for _, placement := range got.GetPlacements() {
		if placement.GetRegion() == testRegion {
			region = placement
		}
	}
	if region.GetStartedAt() == nil || region.GetCompletedAt() != nil {
		t.Fatalf("region out of restarts after it was ready = started %v completed %v",
			region.GetStartedAt(), region.GetCompletedAt())
	}
	if got.GetStatus() != deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_DEPLOYING ||
		got.GetStartedAt() != nil || got.GetCompletedAt() != nil {
		t.Fatalf("deployment = status %s started %v completed %v",
			got.GetStatus(), got.GetStartedAt(), got.GetCompletedAt())
	}
}
