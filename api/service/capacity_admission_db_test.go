package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const roomNodeMemory = 4 << 30

// reportRoom sends a capacity report from the fixture cluster with one node per free CPU amount.
func (f *deployFixture) reportRoom(t *testing.T, freeCPU ...int64) {
	t.Helper()
	heartbeat := healthyHeartbeat()
	heartbeat.Capacity.Nodes = nil
	for i, cpu := range freeCPU {
		heartbeat.Capacity.Nodes = append(heartbeat.Capacity.Nodes, &agentv1.NodeRoom{
			Name: string(rune('a' + i)), Platform: testPlatform,
			CpuMillicoresFree: cpu, MemoryBytesFree: roomNodeMemory, PodsFree: 100,
		})
	}
	f.agentServer().recordCurrentHeartbeat(t.Context(), f.clusterID, heartbeat)
}

// deployReplicas deploys replicas of the test default size, 150m CPU and 192Mi memory, of the
// resource to the fixture cluster.
func (f *deployFixture) deployReplicas(resourceID uuid.UUID, replicas int32) error {
	return f.deployWith(resourceID, replicas, func(*testDeploymentParams) {})
}

// deployWith is deployReplicas with the deployment's parameters changed by change.
func (f *deployFixture) deployWith(resourceID uuid.UUID, replicas int32, change func(*testDeploymentParams)) error {
	ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{
		UserID: f.userID, ActorType: genDb.DeploymentActorTypeUser, Method: genDb.DeploymentMethodCli,
	})
	return withTx(ctx, f.pool, func(qtx *genDb.Queries) error {
		counts, err := f.counts(ctx, qtx)
		if err != nil {
			return err
		}
		params := f.paramsFor(f.clusterID)
		params.ResourceID, params.Replicas = resourceID, replicas
		change(&params)
		_, err = recordTestDeployment(ctx, qtx, counts, params, staticSpec)
		return err
	})
}

// deployBuilt deploys replicas of the resource from the build, which has not finished.
func (f *deployFixture) deployBuilt(resourceID uuid.UUID, replicas int32, buildID string) error {
	return f.deployWith(resourceID, replicas, func(params *testDeploymentParams) {
		params.Spec = []byte(`{"platform":"linux/amd64","build":{"type":"dockerfile","buildId":"` + buildID + `"}}`)
	})
}

func (f *deployFixture) addService(t *testing.T, name string) uuid.UUID {
	t.Helper()
	return f.tenant.resource(t, f.workspaceID(t), name, &resourcev1.ServiceSpec{
		Routing: &resourcev1.RoutingConfig{Port: new(int32(8080))},
	})
}

func wantNoRoom(t *testing.T, err error, want string) {
	t.Helper()
	if !errors.Is(err, errNoRoom) {
		t.Fatalf("deploy = %v, want %v", err, errNoRoom)
	}
	wantCode(t, err, errNoRoom.Code())
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("refusal = %q, want it to say %q", err, want)
	}
}

func TestADeployThatFitsIsAdmitted(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.reportRoom(t, 300, 150)
	if err := f.deployReplicas(f.resourceID, 3); err != nil {
		t.Fatalf("deploy of 3 replicas onto room for 3: %v", err)
	}
	var replicas int32
	var cpu, memory int64
	if err := f.pool.QueryRow(t.Context(), `
SELECT (h->>'replicas')::int, (h->>'cpu')::bigint, (h->>'memory')::bigint
FROM placements p CROSS JOIN LATERAL jsonb_array_elements(p.capacity_holds) h WHERE p.resource_id=$1`, f.resourceID).
		Scan(&replicas, &cpu, &memory); err != nil {
		t.Fatal(err)
	}
	if replicas != 3 || cpu != 150 || memory != 192<<20 {
		t.Fatalf("admitted %d replicas of %dm and %d bytes, want 3 of 150m and 192Mi", replicas, cpu, memory)
	}
}

func TestADeployThatFitsOnlyInTheClusterSumIsRefused(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.reportRoom(t, 100, 100, 100)
	wantNoRoom(
		t,
		f.deployReplicas(f.resourceID, 1),
		"us-ca-1 has room right now for 0 of the 1 replicas the deployment starts at once, 150m CPU and 192Mi memory each",
	)
}

func TestTheRoomAdmittedSinceTheLastReportIsHeld(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	other := f.addService(t, "other")
	f.reportRoom(t, 300)
	if err := f.deployReplicas(f.resourceID, 2); err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	wantNoRoom(t, f.deployReplicas(other, 1), "room right now for 0 of the 1 replicas")

	// The next report already counts the first deploy's replicas in the room it reports.
	f.reportRoom(t, 150)
	if err := f.deployReplicas(other, 1); err != nil {
		t.Fatalf("deploy after a report that shows room: %v", err)
	}
}

func TestADeployToAClusterThatHasNotReportedItsRoomIsRefused(t *testing.T) {
	t.Parallel()
	f := newSilentDeployFixture(t)
	wantNoRoom(t, f.deployReplicas(f.resourceID, 1), "us-ca-1 has not reported its free room yet")
}

func TestARedeployNeedsRoomForTheReplicasItsRolloutAdds(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.reportRoom(t, 600)
	if err := f.deployReplicas(f.resourceID, 4); err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	f.finishRollouts(t)
	f.reportRoom(t, 0)
	wantNoRoom(t, f.deployReplicas(f.resourceID, 4), "for 0 of the 1 replicas")

	f.reportRoom(t, 150)
	if err := f.deployReplicas(f.resourceID, 4); err != nil {
		t.Fatalf("redeploy with room for one more replica: %v", err)
	}
}

func TestPlanAndApplyRefuseADeployThatDoesNotFit(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	file := planFileHeader + applyFileWorker
	f.reportRoom(t, 50)

	planned, err := plan(t, f, file, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	want := "not enough free room: us-ca-1 has room right now for 0 of the 1 replicas " +
		"the deployment starts at once, 100m CPU and 64Mi memory each"
	errs := planned.GetErrors()
	if len(errs) != 1 || errs[0].GetPath() != "regions."+testRegion || errs[0].GetMessage() != want {
		t.Fatalf("plan errors = %v, want %q at regions.us-ca-1", errs, want)
	}
	_, err = applyFile(t, f, file, applyOptions{}, f.applyScopes(t))
	refused := wantRefusal(t, err).GetErrors()
	if len(refused) != 1 || refused[0].GetMessage() != want {
		t.Fatalf("apply refusal = %v, want the plan's error", refused)
	}

	f.reportRoom(t, 100)
	if planned, err = plan(t, f, file, f.workspaceReadScopes(t)); err != nil || len(planned.GetErrors()) != 0 {
		t.Fatalf("plan with room = %v, %v, want no errors", planned.GetErrors(), err)
	}
	if _, err = applyFile(t, f, file, applyOptions{}, f.applyScopes(t)); err != nil {
		t.Fatalf("apply with room: %v", err)
	}
}

func TestPlanCountsTheRoomItsEarlierServicesTake(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	second := strings.ReplaceAll(strings.Replace(applyFileWorker, "domains: [worker.loco.test]\n    ", "", 1),
		applyWorker, "zworker")
	file := planFileHeader + applyFileWorker + second
	f.reportRoom(t, 150)

	planned, err := plan(t, f, file, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	errs := planned.GetErrors()
	if len(errs) != 1 || errs[0].GetService() != "zworker" ||
		!strings.Contains(errs[0].GetMessage(), "for 0 of the 1 replicas") {
		t.Fatalf("plan errors = %v, want only the second service refused", errs)
	}
}

func TestARollbackAUserAsksForNeedsRoom(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.reportRoom(t, 150)
	if err := f.deployReplicas(f.resourceID, 1); err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	f.reportRoom(t, 0)
	rollback := func(params *testDeploymentParams) { params.Trigger = genDb.DeploymentTriggerRollback }
	wantNoRoom(t, f.deployWith(f.resourceID, 3, rollback), "for 0 of the 3 replicas")
}

func TestAScaleToAZeroSizeIsRefusedAsInvalid(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
		t.Fatalf("create deployment: %v", err)
	}
	f.finishRollouts(t)
	server := NewResourceServer(
		f.pool,
		f.queries,
		testServiceDefaults(),
		testClusterSilentAfter,
		limits.Defaults(),
		nil,
		nil,
		nil,
		BucketConfig{},
	)
	ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{
		ActorType: genDb.DeploymentActorTypeUser,
		Method:    genDb.DeploymentMethodWeb,
		Scopes: []genDb.EntityScope{
			{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeWrite},
		},
	})
	_, err := server.ScaleResource(ctx, &resourcev1.ScaleResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Cpu: new("0"),
	})
	wantCode(t, err, connect.CodeInvalidArgument)
}

func TestAnAutoscaledRedeploySurgesFromTheReplicasRunning(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	autoscaled := func(params *testDeploymentParams) {
		params.Scalers = &deploymentv1.Scalers{Enabled: true, CpuTarget: new(int32(70))}
	}
	f.reportRoom(t, 600)
	if err := f.deployWith(f.resourceID, 2, autoscaled); err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	f.finishRollouts(t)
	if _, err := f.pool.Exec(t.Context(), "UPDATE placements SET ready_replicas = 8 WHERE resource_id = $1",
		f.resourceID); err != nil {
		t.Fatal(err)
	}
	// The autoscaler runs 8, so the rollout starts 2 more, not the 1 its minimum of 2 would.
	f.reportRoom(t, 150)
	wantNoRoom(t, f.deployWith(f.resourceID, 2, autoscaled), "for 1 of the 2 replicas")
}

func TestAnAutoscaledRedeployWithStartingReplicasNeedsSurgeRoom(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	autoscaled := func(params *testDeploymentParams) {
		params.Scalers = &deploymentv1.Scalers{Enabled: true, CpuTarget: new(int32(70))}
	}
	f.reportRoom(t, 600)
	if err := f.deployWith(f.resourceID, 2, autoscaled); err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	p := f.placement(t, f.clusterID)
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, &agentv1.PlacementStatus{
		PlacementId:      p.ID.String(),
		ObservedRevision: p.DesiredRevision,
		Available:        true,
		Healthy:          true,
		Deployed:         true,
		ReadyReplicas:    2,
		DesiredReplicas:  8,
	})
	f.reportRoom(t, 150)
	err := f.deployWith(f.resourceID, 2, autoscaled)
	wantNoRoom(t, err, "for 1 of the 2 replicas")
}

func TestAPlacementWaitingForItsBuildHoldsItsRoomUntilAReportFollowsItsPlacement(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	other := f.addService(t, "other")
	buildID := f.queued(t)
	f.reportRoom(t, 300)
	if err := f.deployBuilt(f.resourceID, 2, buildID); err != nil {
		t.Fatalf("deploy waiting for the build: %v", err)
	}
	// Reports taken while the build runs cannot show its replicas.
	f.reportRoom(t, 300)
	wantNoRoom(t, f.deployReplicas(other, 1), "for 0 of the 1 replicas")

	status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	status.ImageDigest = testImageDigest
	if err := f.agentServer().recordBuildStatus(f.ctx, f.clusterID, uuid.MustParse(buildID), status); err != nil {
		t.Fatal(err)
	}
	wantNoRoom(t, f.deployReplicas(other, 1), "for 0 of the 1 replicas")

	f.reportRoom(t, 150)
	if err := f.deployReplicas(other, 1); err != nil {
		t.Fatalf("deploy after a report taken once the build's replicas were placed: %v", err)
	}
}

func TestAReplacementDoesNotWaitForTheRoomOfThePlacementItCancels(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	buildID := f.queued(t)
	f.reportRoom(t, 300)
	if err := f.deployBuilt(f.resourceID, 2, buildID); err != nil {
		t.Fatalf("deploy waiting for the build: %v", err)
	}
	if err := f.deployBuilt(f.resourceID, 2, buildID); err != nil {
		t.Fatalf("replacing deploy: %v", err)
	}
}

func TestADeployWaitingForItsBuildDoesNotHideTheReplicasRunning(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	buildID := f.queued(t)
	f.reportRoom(t, 64000)
	if err := f.deployReplicas(f.resourceID, 8); err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	f.finishRollouts(t)
	// 8 replicas run; a rollout of 8 more starts 2 beyond them.
	f.reportRoom(t, 300)
	if err := f.deployBuilt(f.resourceID, 8, buildID); err != nil {
		t.Fatalf("deploy waiting for the build: %v", err)
	}
	if err := f.deployReplicas(f.resourceID, 8); err != nil {
		t.Fatalf("replacement of the deploy waiting for the build: %v", err)
	}
}

func TestAReplacementDoesNotCountTheReplicasOfAPlacementThatNeverDeployed(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.reportRoom(t, 600)
	if err := f.deployReplicas(f.resourceID, 4); err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	// The first deploy's replicas never started, so the replacement starts all 4 of its own.
	f.reportRoom(t, 450)
	wantNoRoom(t, f.deployReplicas(f.resourceID, 4), "for 3 of the 4 replicas")
}

func TestPlanFreesTheRoomOfThePlacementAnUpdateCancels(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	worker := func(name, logLevel, replicas string) string {
		return "  " + name + ":\n    image: nginx:1.27\n    port: 8080\n    env: { LOG_LEVEL: " + logLevel + " }\n" +
			"    regions:\n      us-ca-1: { cpu: 150m, memory: 64Mi, replicas: { min: " + replicas +
			", max: " + replicas + " } }\n"
	}
	f.reportRoom(t, 600)
	applyOK(t, f, planFileHeader+worker(applyWorker, "info", "2"), applyOptions{})

	// The update cancels the first placement, which never deployed, so its 300m return before the
	// update takes 300m and the new service 150m.
	planned, err := plan(t, f, planFileHeader+worker(applyWorker, "debug", "2")+worker("zworker", "info", "1"),
		f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(planned.GetErrors()) != 0 {
		t.Fatalf("plan errors = %v, want none", planned.GetErrors())
	}
}

func TestDisablingAutoscalingIgnoresUnscheduledDesiredReplicas(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	autoscaled := func(params *testDeploymentParams) {
		params.Scalers = &deploymentv1.Scalers{Enabled: true, CpuTarget: new(int32(70))}
	}
	f.reportRoom(t, 600)
	if err := f.deployWith(f.resourceID, 2, autoscaled); err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	p := f.placement(t, f.clusterID)
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, &agentv1.PlacementStatus{
		PlacementId:      p.ID.String(),
		ObservedRevision: p.DesiredRevision,
		Available:        true,
		Healthy:          true,
		Deployed:         true,
		ReadyReplicas:    2,
		DesiredReplicas:  8,
	})
	f.reportRoom(t, 0)
	wantNoRoom(t, f.deployWith(f.resourceID, 2, func(*testDeploymentParams) {}), "for 0 of the 1 replicas")
}

func TestARecoveredDeploymentKeepsItsUnaccountedRoom(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	other := f.addService(t, "other")
	f.reportRoom(t, 300)
	if err := f.deployReplicas(f.resourceID, 1); err != nil {
		t.Fatal(err)
	}
	failed := currentDeploymentReport(t, f.deployFixture)
	failed.Stopped = deployTimedOut()
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, failed)
	if got := f.deploymentStatus(t, uuid.MustParse(failed.GetDeploymentId())); got != genDb.DeploymentStatusFailed {
		t.Fatalf("failed deployment = %s", got)
	}
	buildID := f.queued(t)
	if err := f.deployBuilt(f.resourceID, 1, buildID); err != nil {
		t.Fatal(err)
	}
	wantNoRoom(t, f.deployReplicas(other, 1), "for 0 of the 1 replicas")
	recovered := currentDeploymentReport(t, f.deployFixture)
	recovered.Healthy, recovered.Available, recovered.Deployed, recovered.ReadyReplicas = true, true, true, 1
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, recovered)
	wantNoRoom(t, f.deployReplicas(other, 1), "for 0 of the 1 replicas")
	f.reportRoom(t, 150)
	// A capacity report can account for the recovered workload, but not the pending build.
	wantNoRoom(t, f.deployReplicas(other, 1), "for 0 of the 1 replicas")
}

func TestAnUnaccountedHoldSurvivesReplacement(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	other := f.addService(t, "other")
	f.reportRoom(t, 300)
	if err := f.deployReplicas(f.resourceID, 1); err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	if err := f.deployReplicas(f.resourceID, 1); err != nil {
		t.Fatal(err)
	}
	wantNoRoom(t, f.deployReplicas(other, 1), "for 0 of the 1 replicas")
	f.reportRoom(t, 150)
	if err := f.deployReplicas(other, 1); err != nil {
		t.Fatal(err)
	}
}

func TestAFailedHoldCannotBeReusedByAPendingReplacement(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.reportRoom(t, 150)
	if err := f.deployReplicas(f.resourceID, 1); err != nil {
		t.Fatal(err)
	}
	failed := currentDeploymentReport(t, f.deployFixture)
	failed.Stopped = deployTimedOut()
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, failed)
	buildID := f.queued(t)
	wantNoRoom(t, f.deployBuilt(f.resourceID, 1, buildID), "for 0 of the 1 replicas")
	f.reportRoom(t, 150)
	if err := f.deployBuilt(f.resourceID, 1, buildID); err != nil {
		t.Fatal(err)
	}
}
