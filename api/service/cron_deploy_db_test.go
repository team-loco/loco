package service

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testCronSchedule = "*/5 * * * *"
	testJobUID       = "job-1"
)

// cronJobFixture is a cron job created and deployed through the API in the deploy fixture's
// workspace, with the fixture pointed at it.
type cronJobFixture struct {
	*deployFixture
	resources       *ResourceServer
	ctx             context.Context
	workspaceScopes []genDb.EntityScope
}

func newCronJobFixture(t *testing.T) *cronJobFixture {
	t.Helper()
	f := newDeployFixture(t)
	f.markClustersHealthy(t)
	var workspaceID uuid.UUID
	if err := f.pool.QueryRow(t.Context(), `SELECT workspace_id FROM resources WHERE id = $1`, f.resourceID).
		Scan(&workspaceID); err != nil {
		t.Fatalf("workspace: %v", err)
	}
	server := NewResourceServer(
		f.pool,
		f.queries,
		testServiceDefaults(),
		testClusterSilentAfter,
		limits.Defaults(),
		nil,
		nil,
	)
	scopes := []genDb.EntityScope{
		{EntityType: genDb.EntityTypeWorkspace, EntityID: workspaceID, Scope: genDb.ScopeWrite},
		{EntityType: genDb.EntityTypeWorkspace, EntityID: workspaceID, Scope: genDb.ScopeRead},
	}
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		UserID: f.userID, Scopes: scopes, ActorType: genDb.DeploymentActorTypeUser, Method: genDb.DeploymentMethodWeb,
	})
	created, err := server.CreateResource(ctx, &resourcev1.CreateResourceRequest{
		WorkspaceId: workspaceID.String(), Name: "nightly", Type: resourcev1.ResourceType_RESOURCE_TYPE_CRON,
		EnvironmentId: f.envID.String(),
		Spec:          &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Cron{Cron: testCronSpec()}},
	})
	if err != nil {
		t.Fatalf("create cron job: %v", err)
	}
	f.resourceID = uuid.MustParse(created.GetResourceId())
	cron := &cronJobFixture{deployFixture: f, resources: server, ctx: ctx, workspaceScopes: scopes}
	cron.deployCron(t, &deploymentv1.CronDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
	})
	return cron
}

func testCronSpec() *resourcev1.CronSpec {
	return &resourcev1.CronSpec{
		Schedule: testCronSchedule,
		Regions: map[string]*resourcev1.RegionTarget{
			testRegion: {Enabled: true, Cpu: testRegionCPU, Memory: testRegionMemory},
		},
	}
}

func (f *cronJobFixture) deployCron(t *testing.T, spec *deploymentv1.CronDeploymentSpec) {
	t.Helper()
	if _, err := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
		Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Cron{Cron: spec}},
	}, f.workspaceScopes...); err != nil {
		t.Fatalf("deploy cron job: %v", err)
	}
}

func (f *cronJobFixture) cronSpec(t *testing.T) *locoControllerV1.CronSpec {
	t.Helper()
	var payload locoControllerV1.PlacementPayload
	if err := json.Unmarshal(f.placement(t, f.clusterID).DesiredSpec, &payload); err != nil {
		t.Fatalf("decode desired spec: %v", err)
	}
	if payload.AppSpec.Type != locoControllerV1.ResourceTypeCron || payload.AppSpec.CronSpec == nil {
		t.Fatalf("application = %+v, want a cron Application", payload.AppSpec)
	}
	return payload.AppSpec.CronSpec
}

func TestCronDeployPlacesAScheduleWithItsDefaults(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	spec := f.cronSpec(t)
	if spec.Schedule != testCronSchedule || spec.TimeZone != "UTC" || spec.TimeoutSeconds != 3600 || spec.Retries != 0 {
		t.Fatalf("cron spec = %+v, want the schedule in UTC with the default timeout and no retries", spec)
	}
	if spec.Resources.CPU != testRegionCPU || spec.Container.Image == "" {
		t.Fatalf("cron spec = %+v, want the region's size and a pinned image", spec)
	}
	if n := f.count(t, `SELECT count(*) FROM deployment_placements dp JOIN deployments d ON d.id = dp.deployment_id
WHERE d.resource_id = $1 AND dp.replicas = 1`); n != 1 {
		t.Fatalf("placements of one replica = %d, want 1", n)
	}
	got, err := f.resources.GetResource(f.ctx, &resourcev1.GetResourceRequest{
		Key: &resourcev1.GetResourceRequest_ResourceId{ResourceId: f.resourceID.String()},
	})
	if err != nil {
		t.Fatalf("get resource: %v", err)
	}
	if got.GetResource().GetType() != resourcev1.ResourceType_RESOURCE_TYPE_CRON {
		t.Fatalf("type = %s, want CRON", got.GetResource().GetType())
	}
}

func TestCronScheduleBelowTheMinimumIntervalIsRefused(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	const everyTwoMinutes = "*/2 * * * *"
	spec := &deploymentv1.CronDeploymentSpec{
		Build:    &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
		Schedule: everyTwoMinutes,
	}
	_, err := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
		Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Cron{Cron: spec}},
	})
	wantCode(t, err, connect.CodeInvalidArgument)
	if !strings.Contains(err.Error(), "the minimum is 5m0s") {
		t.Fatalf("deploy error = %v, want it to name the five-minute minimum", err)
	}
	settings, revision := f.settings(t)
	settings.Schedule = everyTwoMinutes
	_, err = f.resources.UpdateResource(f.ctx, &resourcev1.UpdateResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Revision: revision, Cron: settings,
	})
	if codeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "the minimum is 5m0s") {
		t.Fatalf("settings edit to every two minutes: err = %v, want InvalidArgument naming the minimum", err)
	}
	if err := validateCronSchedule("0 3 * * *", "Mars/Olympus", 300); codeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("unknown time zone: err = %v, want InvalidArgument", err)
	}
}

func TestCronRegionsRefuseReplicas(t *testing.T) {
	t.Parallel()
	spec := testCronSpec()
	spec.Regions[testRegion].MinReplicas = 2
	if err := validateCronSpec(spec, testServiceDefaults()); codeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("cron region with replicas: err = %v, want InvalidArgument", err)
	}
}

func (f *cronJobFixture) trigger(t *testing.T) *deploymentv1.CronRun {
	t.Helper()
	resp, err := f.resources.TriggerCronRun(f.ctx, &resourcev1.TriggerCronRunRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
	})
	if err != nil {
		t.Fatalf("run now: %v", err)
	}
	if len(resp.GetRuns()) != 1 ||
		resp.GetRuns()[0].GetOutcome() != deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_PENDING {
		t.Fatalf("runs = %v, want one pending run", resp.GetRuns())
	}
	return resp.GetRuns()[0]
}

func TestRunNowCarriesTheRunUntilItFinishes(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	before := f.placement(t, f.clusterID).DesiredRevision
	run := f.trigger(t)
	if got := f.cronSpec(t).ManualRuns; !slices.Equal(got, []string{run.GetId()}) {
		t.Fatalf("manual runs = %v, want the queued run", got)
	}
	if f.placement(t, f.clusterID).DesiredRevision <= before {
		t.Fatal("Run now did not send the placement again")
	}

	server := f.agentServer()
	generation, err := f.queries.BeginClusterSync(f.ctx, f.clusterID)
	if err != nil {
		t.Fatal(err)
	}
	report := &agentv1.CronRunReport{
		PlacementId: f.placement(
			t,
			f.clusterID,
		).ID.String(),
		JobUid:       testJobUID,
		JobName:      testJobUID,
		RunId:        run.GetId(),
		DeploymentId: f.placement(t, f.clusterID).DeploymentID.String(),
		ScheduledAt:  timestamppb.Now(),
		Outcome:      deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_SUCCEEDED,
		FinishedAt:   timestamppb.Now(),
	}
	if _, err := server.recordCronRun(f.ctx, f.clusterID, generation, report); err != nil {
		t.Fatalf("record run: %v", err)
	}
	if got := f.cronSpec(t).ManualRuns; len(got) != 0 {
		t.Fatalf("manual runs after the run finished = %v, want none", got)
	}
}

func TestRunNowIsRefusedWhilePausedAndPastTheQueue(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	for range maxQueuedCronRuns {
		f.trigger(t)
	}
	_, err := f.resources.TriggerCronRun(f.ctx, &resourcev1.TriggerCronRunRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
	})
	wantCode(t, err, connect.CodeResourceExhausted)

	if _, err = f.resources.SetCronPaused(f.ctx, &resourcev1.SetCronPausedRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Paused: true,
	}); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if !f.cronSpec(t).Suspend {
		t.Fatal("a paused cron job's placement is not suspended")
	}
	_, err = f.resources.TriggerCronRun(f.ctx, &resourcev1.TriggerCronRunRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
	})
	wantCode(t, err, connect.CodeFailedPrecondition)

	if _, err := f.resources.SetCronPaused(f.ctx, &resourcev1.SetCronPausedRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
	}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if f.cronSpec(t).Suspend {
		t.Fatal("a resumed cron job's placement is still suspended")
	}
}

func (f *cronJobFixture) report(t *testing.T, runID, jobUID string, outcome deploymentv1.CronRunOutcome) {
	t.Helper()
	generation, err := f.queries.BeginClusterSync(f.ctx, f.clusterID)
	if err != nil {
		t.Fatal(err)
	}
	placement := f.placement(t, f.clusterID)
	report := &agentv1.CronRunReport{
		PlacementId: placement.ID.String(), JobUid: jobUID, JobName: jobUID, RunId: runID,
		DeploymentId: placement.DeploymentID.String(), ScheduledAt: timestamppb.Now(), Outcome: outcome,
	}
	if outcome != deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_RUNNING {
		report.FinishedAt = timestamppb.Now()
	}
	if _, err = f.agentServer().recordCronRun(f.ctx, f.clusterID, generation, report); err != nil {
		t.Fatalf("record run: %v", err)
	}
}

func (f *cronJobFixture) cancel(t *testing.T, runID string) *deploymentv1.CronRun {
	t.Helper()
	resp, err := f.resources.CancelCronRun(f.ctx, &resourcev1.CancelCronRunRequest{RunId: runID})
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	return resp.GetRun()
}

func TestCancelAsksTheClusterToStopARunNowRequest(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	queued := f.trigger(t)
	if got := f.cancel(t, queued.GetId()).GetOutcome(); got != deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_PENDING {
		t.Fatalf("queued run after cancel = %s, want PENDING until its cluster reports", got)
	}
	spec := f.cronSpec(t)
	if !slices.Equal(spec.ManualRuns, []string{queued.GetId()}) ||
		!slices.Equal(spec.CancelRunIDs, []string{queued.GetId()}) {
		t.Fatalf("manual runs %v, cancel run IDs %v; want the run in both", spec.ManualRuns, spec.CancelRunIDs)
	}
	f.report(t, queued.GetId(), testJobUID, deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_CANCELED)
	spec = f.cronSpec(t)
	if len(spec.ManualRuns) != 0 || len(spec.CancelRunIDs) != 0 {
		t.Fatalf(
			"manual runs %v, cancel run IDs %v after the cluster canceled it; want none",
			spec.ManualRuns,
			spec.CancelRunIDs,
		)
	}
}

func TestCancelOfARunThatFinishedFirstKeepsItsOutcome(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	run := f.trigger(t)
	f.report(t, run.GetId(), testJobUID, deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_RUNNING)
	f.cancel(t, run.GetId())
	if got := f.cronSpec(t).CancelRunIDs; !slices.Equal(got, []string{run.GetId()}) {
		t.Fatalf("cancel run IDs = %v, want the started run", got)
	}
	f.report(t, run.GetId(), testJobUID, deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_SUCCEEDED)
	if got := f.cancel(t, run.GetId()).GetOutcome(); got != deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_SUCCEEDED {
		t.Fatalf("run = %s, want the outcome it finished with", got)
	}
}

func TestCancelStopsAScheduledRunByItsJob(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	f.report(t, "", "job-s", deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_RUNNING)
	var runID string
	if err := f.pool.QueryRow(f.ctx, `SELECT id FROM cron_runs WHERE job_uid = 'job-s'`).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	f.cancel(t, runID)
	if got := f.cronSpec(t).CancelJobUIDs; !slices.Equal(got, []string{"job-s"}) {
		t.Fatalf("cancel job UIDs = %v, want job-s", got)
	}
}

func TestPauseCancelsQueuedRunNowRequests(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	queued := f.trigger(t)
	if _, err := f.resources.SetCronPaused(f.ctx, &resourcev1.SetCronPausedRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Paused: true,
	}); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if got := f.cronSpec(t).CancelRunIDs; !slices.Equal(got, []string{queued.GetId()}) {
		t.Fatalf("cancel run IDs after pause = %v, want the queued run", got)
	}
}

func TestRemovingARegionEndsItsUnstartedRuns(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	queued := f.trigger(t)
	if err := withTx(f.ctx, f.pool, func(qtx *genDb.Queries) error {
		return removePlacement(f.ctx, qtx, f.resourceID, f.envID, f.clusterID)
	}); err != nil {
		t.Fatalf("remove placement: %v", err)
	}
	var outcome string
	if err := f.pool.QueryRow(f.ctx, `SELECT outcome FROM cron_runs WHERE id = $1`, queued.GetId()).
		Scan(&outcome); err != nil {
		t.Fatal(err)
	}
	if outcome != string(genDb.CronRunOutcomeCanceled) {
		t.Fatalf("unstarted run of a removed region = %s, want canceled", outcome)
	}
}

func TestCronJobRefusesRestartAndReplicaScaling(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	scopes := []genDb.EntityScope{
		{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeWrite},
	}
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{UserID: f.userID, Scopes: scopes})
	_, err := f.resources.RestartResource(ctx, &resourcev1.RestartResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
	})
	wantCode(t, err, connect.CodeInvalidArgument)
	_, err = f.resources.ScaleResource(ctx, &resourcev1.ScaleResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Replicas: new(int32(2)),
	})
	wantCode(t, err, connect.CodeInvalidArgument)
	if _, err = f.resources.ScaleResource(ctx, &resourcev1.ScaleResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Memory: new("512Mi"),
	}); err != nil {
		t.Fatalf("scale memory: %v", err)
	}
	if got := f.cronSpec(t).Resources.Memory; got != "512Mi" {
		t.Fatalf("memory after scaling = %s, want 512Mi", got)
	}
}

func TestPauseReachesThePlacedVersionWhileANewerOneBuilds(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	placed := f.placement(t, f.clusterID)
	if _, err := f.pool.Exec(f.ctx, `
WITH newer AS (
    INSERT INTO deployments (resource_id, status, environment_id, spec, spec_version, trigger, requested_by_audit_id)
    SELECT resource_id, 'building', environment_id, spec, spec_version, 'deploy', requested_by_audit_id
    FROM deployments WHERE id = $1 RETURNING id
)
INSERT INTO deployment_placements (deployment_id, cluster_id, region, replicas, status, image)
SELECT id, $2, $3, 1, 'pending', '' FROM newer`, *placed.DeploymentID, f.clusterID, testRegion); err != nil {
		t.Fatalf("queue a newer version behind its build: %v", err)
	}
	if _, err := f.resources.SetCronPaused(f.ctx, &resourcev1.SetCronPausedRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Paused: true,
	}); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if !f.cronSpec(t).Suspend {
		t.Fatal("pause did not reach the placed version while a newer one builds")
	}
}

func TestPlacementsCarryOnlyTheirClustersRunNowRequests(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	if _, err := f.pool.Exec(f.ctx, `
INSERT INTO cron_runs (resource_id, environment_id, cluster_id, region, trigger, scheduled_at, outcome)
VALUES ($1, $2, $3, $4, 'manual', now(), 'pending')`, f.resourceID, f.envID, f.otherCluster, testRegion); err != nil {
		t.Fatalf("queue a run on another cluster: %v", err)
	}
	run := f.trigger(t)
	if got := f.cronSpec(t).ManualRuns; !slices.Equal(got, []string{run.GetId()}) {
		t.Fatalf("manual runs = %v, want only this cluster's run", got)
	}
}

func TestRunNowPrunesFinishedRunHistory(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	if _, err := f.pool.Exec(f.ctx, `
INSERT INTO org_limit_overrides (org_id, cron_run_history, reason)
SELECT w.org_id, 1, 'test' FROM resources r JOIN workspaces w ON w.id = r.workspace_id WHERE r.id = $1`,
		f.resourceID); err != nil {
		t.Fatalf("set the run history limit: %v", err)
	}
	for _, job := range []string{testJobUID, "job-2"} {
		run := f.trigger(t)
		f.report(t, run.GetId(), job, deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_SUCCEEDED)
	}
	f.trigger(t)
	if n := f.count(t, `SELECT count(*) FROM cron_runs WHERE resource_id = $1 AND outcome = 'succeeded'`); n != 1 {
		t.Fatalf("finished runs kept = %d, want 1", n)
	}
}
