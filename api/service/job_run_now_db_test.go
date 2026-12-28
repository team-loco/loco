package service

import (
	"slices"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// deployPendingBuild deploys a version of the job that waits for its build.
func (f *jobFixture) deployPendingBuild(t *testing.T) (*buildFixture, string, uuid.UUID) {
	t.Helper()
	builds := buildFixtureFor(t, f.deployFixture)
	buildID := builds.queued(t)
	response, err := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Regions: []string{testRegion},
		Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Job{
			Job: &deploymentv1.JobDeploymentSpec{
				Build: &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &buildID},
			},
		}},
	}, f.workspaceScopes...)
	if err != nil {
		t.Fatalf("deploy a job waiting for its build: %v", err)
	}
	return builds, buildID, uuid.MustParse(response.GetDeploymentId())
}

func (f *jobFixture) finishBuild(t *testing.T, builds *buildFixture, buildID string) {
	t.Helper()
	status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	status.ImageDigest = testImageDigest
	generation, err := f.queries.GetClusterSyncGeneration(f.ctx, f.clusterID)
	if err != nil {
		t.Fatal(err)
	}
	if err := builds.agentServer().
		recordBuildStatus(f.ctx, f.clusterID, generation, uuid.MustParse(buildID), status); err != nil {
		t.Fatalf("finish build: %v", err)
	}
}

func (f *jobFixture) runVersion(t *testing.T, runID string) uuid.UUID {
	t.Helper()
	var deploymentID uuid.UUID
	if err := f.pool.QueryRow(f.ctx, `SELECT deployment_id FROM job_runs WHERE id = $1`, runID).
		Scan(&deploymentID); err != nil {
		t.Fatalf("run version: %v", err)
	}
	return deploymentID
}

func (f *jobFixture) wantRunRefused(t *testing.T) {
	t.Helper()
	for region, code := range map[string]connect.Code{"": connect.CodeNotFound, testRegion: connect.CodeInvalidArgument} {
		req := &resourcev1.TriggerJobRunRequest{
			ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
		}
		if region != "" {
			req.Region = &region
		}
		_, err := f.resources.TriggerJobRun(f.ctx, req)
		wantCode(t, err, code)
	}
}

func (f *jobFixture) placedVersion(t *testing.T) string {
	t.Helper()
	got, err := f.resources.GetResource(f.ctx, &resourcev1.GetResourceRequest{
		Key: &resourcev1.GetResourceRequest_ResourceId{ResourceId: f.resourceID.String()},
	})
	if err != nil {
		t.Fatalf("get resource: %v", err)
	}
	return got.GetResource().GetEnvironmentStatuses()[0].GetRegions()[0].GetPlacedDeploymentId()
}

func TestRunNowWhileANewVersionBuildsRunsTheDeployedOne(t *testing.T) {
	t.Parallel()
	f := newJobFixture(t, testJobSchedule)
	deployed := *f.placement(t, f.clusterID).DeploymentID
	builds, buildID, building := f.deployPendingBuild(t)
	if got := f.placedVersion(t); got != deployed.String() {
		t.Fatalf("placed version while building = %q, want %s", got, deployed)
	}

	started := f.trigger(t)
	queued := f.trigger(t)
	if got := f.jobSpec(t).ManualRuns; !slices.Equal(got, []string{started.GetId(), queued.GetId()}) {
		t.Fatalf("manual runs = %v, want both runs", got)
	}
	f.report(t, started.GetId(), testJobUID, deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_RUNNING)
	if got := f.runVersion(t, started.GetId()); got != deployed {
		t.Fatalf("running run's version = %s, want the deployed %s", got, deployed)
	}

	f.finishBuild(t, builds, buildID)
	if got := *f.placement(t, f.clusterID).DeploymentID; got != building {
		t.Fatalf("placed version after the build = %s, want %s", got, building)
	}
	if got := f.jobSpec(t).ManualRuns; !slices.Equal(got, []string{started.GetId(), queued.GetId()}) {
		t.Fatalf("manual runs after the new version landed = %v, want both runs once", got)
	}
	// The running Job reports the version it was created with.
	f.reportVersion(t, started.GetId(), testJobUID, deployed,
		deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_SUCCEEDED)
	if got := f.runVersion(t, started.GetId()); got != deployed {
		t.Fatalf("finished run's version = %s, want %s", got, deployed)
	}
	f.report(t, queued.GetId(), "job-2", deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_SUCCEEDED)
	if got := f.runVersion(t, queued.GetId()); got != building {
		t.Fatalf("version of the run started after the build = %s, want %s", got, building)
	}
	if got := f.jobSpec(t).ManualRuns; len(got) != 0 {
		t.Fatalf("manual runs after both finished = %v, want none", got)
	}
}

func TestRunNowIsRefusedWhileTheFirstVersionBuilds(t *testing.T) {
	t.Parallel()
	f := newUndeployedJobFixture(t, testJobSchedule)
	f.deployPendingBuild(t)
	f.wantRunRefused(t)
	if got := f.placedVersion(t); got != "" {
		t.Fatalf("placed version before the first = %q, want none", got)
	}
}

func TestRunNowIsRefusedInARegionMarkedForDeletion(t *testing.T) {
	t.Parallel()
	f := newJobFixture(t, testJobSchedule)
	if err := withTx(f.ctx, f.pool, func(qtx *genDb.Queries) error {
		return removePlacement(f.ctx, qtx, f.resourceID, f.envID, f.clusterID)
	}); err != nil {
		t.Fatalf("remove placement: %v", err)
	}
	f.deployPendingBuild(t)
	f.wantRunRefused(t)
	if got := f.placedVersion(t); got != "" {
		t.Fatalf("placed version of a removed region = %q, want none", got)
	}
}
