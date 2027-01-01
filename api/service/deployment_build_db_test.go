package service

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"buf.build/go/protovalidate"

	"github.com/google/uuid"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func deployBuild(t *testing.T, f *buildFixture, buildID string) uuid.UUID {
	t.Helper()
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	response, err := deployService(t, f.deployFixture, &deploymentv1.ServiceDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &buildID},
	})
	if err != nil {
		t.Fatal(err)
	}
	return uuid.MustParse(response.GetDeploymentId())
}

func TestDeploymentWaitsForBuild(t *testing.T) {
	t.Parallel()
	for _, initial := range []genDb.BuildStatus{
		genDb.BuildStatusAwaitingUpload,
		genDb.BuildStatusQueued,
		genDb.BuildStatusRunning,
	} {
		t.Run(string(initial), func(t *testing.T) {
			f := newBuildFixture(t)
			buildID := f.create(t, 10).GetBuildId()
			if initial != genDb.BuildStatusAwaitingUpload {
				f.uploadFor(t, buildID, 10)
				if _, err := f.start(buildID); err != nil {
					t.Fatal(err)
				}
			}
			if initial == genDb.BuildStatusRunning {
				status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_RUNNING)
				if err := f.agentServer().
					recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); err != nil {
					t.Fatal(err)
				}
			}
			id := deployBuild(t, f, buildID)
			before, getErr := f.queries.GetDeploymentByID(f.ctx, id)
			if getErr != nil {
				t.Fatal(getErr)
			}
			if before.BuildID == nil || before.BuildID.String() != buildID || before.ImageDigest != "" {
				t.Fatalf("pending build link/image: %+v", before)
			}
			if got := f.deploymentStatus(t, id); got != genDb.DeploymentStatusBuilding {
				t.Fatalf("status=%s", got)
			}
			if n := f.count(
				t,
				`SELECT count(*) FROM placements WHERE resource_id=$1 AND desired_spec IS NOT NULL`,
			); n != 0 {
				t.Fatalf("placements=%d", n)
			}
			if initial == genDb.BuildStatusAwaitingUpload {
				f.uploadFor(t, buildID, 10)
				if _, err := f.start(buildID); err != nil {
					t.Fatal(err)
				}
			}
			status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
			status.ImageDigest = testImageDigest
			if err := f.agentServer().
				recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); err != nil {
				t.Fatal(err)
			}
			if got := f.deploymentStatus(t, id); got != genDb.DeploymentStatusDeploying {
				t.Fatalf("status=%s", got)
			}
			p := f.placement(t, f.clusterID)
			if p.DeploymentID == nil || *p.DeploymentID != id {
				t.Fatalf("placement deployment=%v", p.DeploymentID)
			}
			after, err := f.queries.GetDeploymentByID(f.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before.Spec, after.Spec) {
				t.Fatal("build completion changed the deployment snapshot")
			}
			wantImage := f.row(t, buildID).ImageRepository + "@" + testImageDigest
			if after.ImageRepository+"@"+after.ImageDigest != wantImage {
				t.Fatalf("stored image: %+v", after)
			}
			if got := f.getDeployment(t, id.String()).GetSpec().GetService().GetBuild().GetImage(); got != wantImage {
				t.Fatalf("API image = %q, want %q", got, wantImage)
			}
			payload := desiredPayload(t, f.deployFixture)
			if got := payload.AppSpec.ServiceSpec.Deployment.Image; got != f.row(
				t,
				buildID,
			).ImageRepository+"@"+testImageDigest {
				t.Fatalf("image=%s", got)
			}
		})
	}
}

func TestDeploymentTakesTheCommitOfARepositoryBuild(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	buildID := f.create(t, 10).GetBuildId()
	if _, err := f.pool.Exec(f.ctx, `UPDATE builds SET source_type = 'github', git_commit = $2 WHERE id = $1`,
		buildID, acmeCommit); err != nil {
		t.Fatalf("mark build as a repository's: %v", err)
	}

	deployment, err := f.queries.GetDeploymentByID(f.ctx, deployBuild(t, f, buildID))
	if err != nil {
		t.Fatal(err)
	}
	if deployment.CommitSha == nil || *deployment.CommitSha != acmeCommit || deployment.CommitDirty {
		t.Fatalf("commit = %v, dirty %v, want the build's %s", deployment.CommitSha, deployment.CommitDirty, acmeCommit)
	}
}

func TestDeploymentBuildPreservesEnvironment(t *testing.T) {
	t.Parallel()
	for _, inherit := range []bool{false, true} {
		t.Run(map[bool]string{false: "requested", true: "inherited"}[inherit], func(t *testing.T) {
			f := newBuildFixture(t)
			seedDeployment(t, f.deployFixture, sameRegionSpec)
			provider := newTestKeyProvider(t, "k1")
			f.storeSecret(t, provider, databaseURLName, stripeValue)
			f.storeSecret(t, provider, sessionKeyName, sessionKeyValue)
			wantEnv := map[string]string{"BUILD_MODE": releaseMode, "BUILD_LABEL": "queued-build"}
			wantSecretEnv := secretEnvOf([]string{databaseURLName, sessionKeyName})
			variables := maps.Clone(wantEnv)
			maps.Copy(variables, wantSecretEnv)
			request := &deploymentv1.CreateDeploymentRequest{
				ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Regions: []string{testRegion},
			}
			if inherit {
				previous := imageService()
				previous.Env = map[string]string{"BUILD_LABEL": "earlier"}
				request.Spec = &deploymentv1.DeploymentSpec{
					Spec: &deploymentv1.DeploymentSpec_Service{Service: previous},
				}
				if _, err := deployRequest(t, f.deployFixture, request); err != nil {
					t.Fatal(err)
				}
				f.finishRollouts(t)
			}
			buildID := f.queued(t)
			service := &deploymentv1.ServiceDeploymentSpec{
				Build: &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &buildID},
				Env:   variables,
			}
			request.Spec = &deploymentv1.DeploymentSpec{
				Spec: &deploymentv1.DeploymentSpec_Service{Service: service},
			}
			response, err := deployRequest(t, f.deployFixture, request, f.workspaceReadScopes(t)...)
			if err != nil {
				t.Fatal(err)
			}
			id := uuid.MustParse(response.GetDeploymentId())
			if got := f.deploymentStatus(t, id); got != genDb.DeploymentStatusBuilding {
				t.Fatalf("status=%s", got)
			}
			deployment, err := getDeployment(f.ctx, f.queries, id)
			if err != nil {
				t.Fatal(err)
			}
			if got := deployment.GetSpec().GetService().GetEnv(); !maps.Equal(got, variables) {
				t.Errorf("deployment spec env=%v, want %v", got, variables)
			}
			status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
			status.ImageDigest = testImageDigest
			if statusErr := f.agentServer().
				recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); statusErr != nil {
				t.Fatal(statusErr)
			}
			if got := desiredPayload(t, f.deployFixture).AppSpec.ServiceSpec.Deployment.Env; !maps.Equal(got, wantEnv) {
				t.Errorf("env=%v, want %v", got, wantEnv)
			}
			if got := f.placement(t, f.clusterID).SecretEnv; !maps.Equal(got, wantSecretEnv) {
				t.Errorf("secret env=%v, want %v", got, wantSecretEnv)
			}
			stored, err := f.queries.GetDeploymentByID(f.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			rollback, err := converter.StoredDeploymentSpec(stored, genDb.ResourceTypeService)
			if err != nil {
				t.Fatal(err)
			}
			latest := imageService()
			latest.Env = map[string]string{"BUILD_MODE": "updated"}
			f.finishRollouts(t)
			if _, err := deployService(t, f.deployFixture, latest); err != nil {
				t.Fatal(err)
			}
			f.finishRollouts(t)
			if _, err := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
				ResourceId:    f.resourceID.String(),
				Regions:       []string{testRegion},
				EnvironmentId: f.envID.String(),
				Spec: &deploymentv1.DeploymentSpec{
					Spec: &deploymentv1.DeploymentSpec_Service{Service: rollback.GetService()},
				},
			}, f.workspaceReadScopes(t)...); err != nil {
				t.Fatal(err)
			}
			got := desiredPayload(t, f.deployFixture).AppSpec.ServiceSpec.Deployment.Env
			if !maps.Equal(got, wantEnv) {
				t.Errorf("rollback env=%v, want %v", got, wantEnv)
			}
		})
	}
}

func TestDeploymentBuildOutcomes(t *testing.T) {
	t.Parallel()
	for _, canceled := range []bool{false, true} {
		t.Run(map[bool]string{false: "failed", true: "canceled"}[canceled], func(t *testing.T) {
			f := newBuildFixture(t)
			buildID := f.queued(t)
			id := deployBuild(t, f, buildID)
			if canceled {
				if _, err := f.cancel(buildID); err != nil {
					t.Fatal(err)
				}
			} else {
				status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_FAILED)
				status.Message = "build stage failed: exit code 1"
				if err := f.agentServer().
					recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); err != nil {
					t.Fatal(err)
				}
				deployment, err := getDeployment(f.ctx, f.queries, id)
				if err != nil {
					t.Fatal(err)
				}
				if problem := deployment.GetPlacements()[0].GetProblem(); problem.GetReason() != "build_failed" ||
					problem.GetDetail() != status.GetMessage() || problem.GetLogsQuery() != "build:"+buildID {
					t.Fatalf("problem=%v", problem)
				}
			}
			want := genDb.DeploymentStatusFailed
			if canceled {
				want = genDb.DeploymentStatusCanceled
			}
			if got := f.deploymentStatus(t, id); got != want {
				t.Fatalf("status=%s", got)
			}
			canceledBy := f.getDeployment(t, id.String()).GetCanceledBy()
			if want := f.get(t, buildID).GetCanceledBy(); !proto.Equal(canceledBy, want) {
				t.Fatalf("deployment canceled by %v, want its build's canceler %v", canceledBy, want)
			}
			if canceled && canceledBy.GetId() != f.userID.String() {
				t.Fatalf("deployment canceled by %v, want the user who canceled its build", canceledBy)
			}
			if n := f.count(
				t,
				`SELECT count(*) FROM placements WHERE resource_id=$1 AND desired_spec IS NOT NULL`,
			); n != 0 {
				t.Fatalf("placements=%d", n)
			}
		})
	}
}

func TestDeploymentBuildActivity(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	buildID := f.queued(t)
	id := deployBuild(t, f, buildID)
	conn, acquireErr := f.pool.Acquire(f.ctx)
	if acquireErr != nil {
		t.Fatal(acquireErr)
	}
	defer conn.Release()
	if _, err := conn.Exec(f.ctx, "LISTEN deployment_activity"); err != nil {
		t.Fatal(err)
	}
	stages := []string{"Fetch", "Prepare", "Build", "Push"}
	stageTimes := make([]time.Time, 0, len(stages))
	for _, stage := range stages {
		since := time.Now().Add(-time.Second).Truncate(time.Microsecond)
		stageTimes = append(stageTimes, since)
		status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_RUNNING)
		status.Stage, status.StageSince = stage, timestamppb.New(since)
		for range 2 {
			if err := f.agentServer().
				recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); err != nil {
				t.Fatal(err)
			}
			status.StageSince = timestamppb.New(since.Add(time.Second))
		}
		if got := f.get(t, buildID).GetStage(); got != stage {
			t.Fatalf("GetBuild stage=%q, want %q", got, stage)
		}
	}
	ctx, cancel := context.WithTimeout(f.ctx, time.Second)
	defer cancel()
	notification, err := conn.Conn().WaitForNotification(ctx)
	if err != nil || notification.Payload != id.String() {
		t.Fatalf("notification=%v %v", notification, err)
	}
	rows, err := f.queries.ListDeploymentActivity(
		f.ctx,
		genDb.ListDeploymentActivityParams{DeploymentID: id, PageSize: 200},
	)
	if err != nil {
		t.Fatal(err)
	}
	messages := make([]string, 0, len(rows))
	for i, row := range rows {
		if row.Seq != int64(i+1) {
			t.Fatalf("seq=%d", row.Seq)
		}
		messages = append(messages, row.Message)
		if i < len(stageTimes) && !row.At.Equal(stageTimes[i]) {
			t.Fatalf("%s at %v, want %v", row.Message, row.At, stageTimes[i])
		}
	}
	if want := []string{
		"Fetching source",
		"Preparing",
		"Building image",
		"Pushing image",
	}; !slices.Equal(
		messages,
		want,
	) {
		t.Fatalf("messages=%v", messages)
	}
}

func TestUnknownBuildStageStillSettlesTheBuild(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	buildID := f.queued(t)
	id := deployBuild(t, f, buildID)
	status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_FAILED)
	status.Stage, status.Message = "Unpack", "unpack step failed"
	if err := f.agentServer().recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); err != nil {
		t.Fatal(err)
	}
	build := f.row(t, buildID)
	if build.Status != genDb.BuildStatusFailed || build.Message != "unpack step failed" || build.Stage != "" {
		t.Fatalf("build status=%s message=%q stage=%q, want failed with the message and no stage",
			build.Status, build.Message, build.Stage)
	}
	if got := f.deploymentStatus(t, id); got != genDb.DeploymentStatusFailed {
		t.Fatalf("deployment=%s", got)
	}
}

func TestNewDeploymentCancelsBuildingDeployment(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	buildID := f.queued(t)
	first := deployBuild(t, f, buildID)
	second := deployBuild(t, f, buildID)
	if got := f.deploymentStatus(t, first); got != genDb.DeploymentStatusCanceled {
		t.Fatalf("status=%s", got)
	}
	status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	status.ImageDigest = testImageDigest
	if err := f.agentServer().recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); err != nil {
		t.Fatal(err)
	}
	if got := f.deploymentStatus(t, first); got != genDb.DeploymentStatusCanceled {
		t.Fatalf("replaced status=%s", got)
	}
	if got := f.deploymentStatus(t, second); got != genDb.DeploymentStatusDeploying {
		t.Fatalf("current status=%s", got)
	}
}

func TestDeploymentBuildSuccessRollsBackWithPlacementFailure(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	buildID := f.queued(t)
	id := deployBuild(t, f, buildID)
	if _, err := f.pool.Exec(f.ctx, `CREATE FUNCTION reject_placement() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'injected placement failure'; END; $$;
 CREATE TRIGGER reject_placement BEFORE INSERT ON placements
 FOR EACH ROW EXECUTE FUNCTION reject_placement()`); err != nil {
		t.Fatal(err)
	}
	status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	status.ImageDigest = testImageDigest
	if err := f.agentServer().recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); err == nil {
		t.Fatal("success committed despite placement failure")
	}
	if got := f.row(t, buildID).Status; got != genDb.BuildStatusQueued {
		t.Fatalf("build=%s", got)
	}
	if got := f.deploymentStatus(t, id); got != genDb.DeploymentStatusBuilding {
		t.Fatalf("deployment=%s", got)
	}
}

func TestBuildingDeploymentPreservesPreviousPlacement(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	previous, err := f.deployTo(f.ctx, f.otherCluster, staticSpec)
	if err != nil {
		t.Fatal(err)
	}
	p := f.placement(t, f.otherCluster)
	f.agentServer().recordStatus(f.ctx, f.otherCluster, 0, &agentv1.PlacementStatus{
		PlacementId: p.ID.String(), ObservedRevision: p.DesiredRevision, Available: true, Healthy: true, Deployed: true,
	})
	buildID := f.queued(t)
	id := deployBuild(t, f, buildID)
	if old := f.placement(t, f.otherCluster); old.DesiredDeleted || *old.DeploymentID != previous {
		t.Fatalf("previous placement=%+v", old)
	}
	status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	status.ImageDigest = testImageDigest
	if err := f.agentServer().recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); err != nil {
		t.Fatal(err)
	}
	if old := f.placement(t, f.otherCluster); !old.DesiredDeleted {
		t.Fatal("previous cluster placement not retired")
	}
	if got := f.deploymentStatus(t, previous); got != genDb.DeploymentStatusRunning {
		t.Fatalf("previous=%s", got)
	}
	if current := f.placement(t, f.clusterID); current.DeploymentID == nil || *current.DeploymentID != id {
		t.Fatalf("current=%+v", current)
	}
}

func TestBuildDeploymentUsesStoredSpecAndCurrentResource(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	buildID := f.queued(t)
	deployBuild(t, f, buildID)
	if _, err := f.pool.Exec(f.ctx, `UPDATE resource_environments SET
 spec=jsonb_set(spec,'{regions,us-ca-1,cpu}','"900m"')
WHERE resource_id=$1 AND environment_id=$2`, f.resourceID, f.envID); err != nil {
		t.Fatal(err)
	}
	status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	status.ImageDigest = testImageDigest
	if err := f.agentServer().recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); err != nil {
		t.Fatal(err)
	}
	payload := desiredPayload(t, f.deployFixture)
	if got := payload.AppSpec.ServiceSpec.Resources.CPU; got != testRegionCPU {
		t.Fatalf("cpu=%s", got)
	}
}

func TestBuildFailureProblemSurvivesBuildHistoryPruning(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	buildID := f.queued(t)
	id := deployBuild(t, f, buildID)
	status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_FAILED)
	status.Message = "build stage failed: exit code 1"
	if err := f.agentServer().recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); err != nil {
		t.Fatal(err)
	}
	if _, err := f.queries.PruneBuildHistory(
		f.ctx,
		genDb.PruneBuildHistoryParams{ResourceID: f.resourceID, Keep: 0},
	); err != nil {
		t.Fatal(err)
	}
	deployment, err := getDeployment(f.ctx, f.queries, id)
	if err != nil {
		t.Fatal(err)
	}
	if problem := deployment.GetPlacements()[0].GetProblem(); problem.GetReason() != "build_failed" ||
		problem.GetDetail() != status.GetMessage() ||
		problem.GetSince() == nil {
		t.Fatalf("problem=%v", problem)
	}
}

func TestABuildingDeploymentShowsTheServingReplicas(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	serving := imageDeployment(t, f.deployFixture)
	p := f.placement(t, f.clusterID)
	f.agentServer().recordStatus(f.ctx, f.clusterID, 0, &agentv1.PlacementStatus{
		PlacementId: p.ID.String(), DeploymentId: serving.String(), ObservedRevision: p.DesiredRevision,
		ReadyReplicas: 1, Available: true, Healthy: true, Deployed: true,
		Replicas: []*deploymentv1.Replica{{Uid: "serving-pod", DeploymentId: serving.String(), Ready: true,
			State: string(loco.ReplicaServing), PlacementRevision: p.DesiredRevision}},
	})
	building := deployBuild(t, f, f.queued(t))

	view := func(id uuid.UUID) *deploymentv1.DeploymentPlacement {
		t.Helper()
		deployment, err := getDeployment(f.ctx, f.queries, id)
		if err != nil {
			t.Fatal(err)
		}
		return deployment.GetPlacements()[0]
	}
	desired := view(building)
	if !desired.GetLive() || desired.GetStatus() != deploymentv1.PlacementStatus_PLACEMENT_STATUS_PENDING ||
		len(desired.GetReplicas()) != 1 || desired.GetReplicas()[0].GetDeploymentId() != serving.String() {
		t.Fatalf("building placement = %v, want live and pending with the serving replica", desired)
	}
	if previous := view(serving); previous.GetLive() ||
		previous.GetStatus() != deploymentv1.PlacementStatus_PLACEMENT_STATUS_RUNNING {
		t.Fatalf("serving placement = %v, want running and no longer the region's desired deployment", previous)
	}
	server := &ResourceServer{db: f.pool, queries: f.queries}
	statuses, err := server.environmentStatuses(f.ctx, []uuid.UUID{f.resourceID})
	if err != nil {
		t.Fatal(err)
	}
	region := statuses[f.resourceID][0].GetRegions()[0]
	if region.GetDeploymentId() != building.String() ||
		region.GetPlacementStatus() != deploymentv1.PlacementStatus_PLACEMENT_STATUS_PENDING ||
		region.GetReadyReplicas() != 1 || len(region.GetReplicas()) != 1 ||
		region.GetReplicas()[0].GetDeploymentId() != serving.String() {
		t.Fatalf("region = %v, want the building deployment pending beside the serving replica", region)
	}
}

func TestAFailedBuildLeavesTheRollingDeploymentLive(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	rolling := imageDeployment(t, f.deployFixture)
	buildID := f.queued(t)
	deployBuild(t, f, buildID)
	status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_FAILED)
	if err := f.agentServer().recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); err != nil {
		t.Fatal(err)
	}
	if got := f.deploymentStatus(t, rolling); got != genDb.DeploymentStatusDeploying {
		t.Fatalf("rolling deployment = %s, want deploying", got)
	}
	server := &ResourceServer{db: f.pool, queries: f.queries}
	statuses, err := server.environmentStatuses(f.ctx, []uuid.UUID{f.resourceID})
	if err != nil {
		t.Fatal(err)
	}
	if region := statuses[f.resourceID][0].GetRegions()[0]; region.GetDeploymentId() != rolling.String() {
		t.Fatalf("region = %v, want the rolling deployment", region)
	}
}

const buildModeKey = "MODE"

func TestScaleDuringABuildKeepsTheBuildingDeploymentsEnv(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	serving := imageService()
	serving.Env = map[string]string{buildModeKey: "serving"}
	if _, err := createDeploymentWith(t, f.deployFixture, sameRegionSpec, serving); err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	buildID := f.queued(t)
	building, err := deployService(t, f.deployFixture, &deploymentv1.ServiceDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &buildID},
		Env:   map[string]string{buildModeKey: "building"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = scaleResource(t, f.deployFixture, 2); err != nil {
		t.Fatal(err)
	}
	live, err := f.queries.GetLiveDeploymentForRegion(f.ctx, genDb.GetLiveDeploymentForRegionParams{
		ResourceID: f.resourceID, EnvironmentID: f.envID, Region: testRegion,
	})
	if err != nil {
		t.Fatal(err)
	}
	source := live.Deployment.SourceDeploymentID
	if live.Deployment.ID.String() == building.GetDeploymentId() ||
		source == nil || source.String() != building.GetDeploymentId() {
		t.Fatalf(
			"live deployment = %+v, want a scale copying the building %s",
			live.Deployment,
			building.GetDeploymentId(),
		)
	}
	scaled, err := converter.DeserializeDeploymentSpec(live.Deployment.Spec, genDb.ResourceTypeService)
	if err != nil {
		t.Fatal(err)
	}
	if env := scaled.GetService().GetEnv(); env[buildModeKey] != "building" {
		t.Fatalf("scaled env = %v, want the building deployment's", env)
	}
}

func TestCreateDeploymentRejectsARepeatedRegion(t *testing.T) {
	t.Parallel()
	req := &deploymentv1.CreateDeploymentRequest{
		ResourceId:    uuid.NewString(),
		EnvironmentId: uuid.NewString(),
		Regions:       []string{testRegion, testRegion},
		Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{
			Service: &deploymentv1.ServiceDeploymentSpec{Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage}},
		}},
	}
	if err := protovalidate.Validate(req); err == nil {
		t.Fatal("a request naming a region twice passed validation")
	}
	req.Regions = []string{testRegion}
	if err := protovalidate.Validate(req); err != nil {
		t.Fatalf("a request naming each region once failed validation: %v", err)
	}
}

func TestDeleteAcknowledgementKeepsAReplacementWaitingForItsBuild(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	first, err := createTestDeployment(t, f.deployFixture, sameRegionSpec)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.cancelDeployment(t, first.GetDeploymentId()); err != nil {
		t.Fatal(err)
	}
	deleted := f.placement(t, f.clusterID)
	buildID := f.queued(t)
	replacement := deployBuild(t, f, buildID)
	server := f.agentServer()
	server.recordApplied(f.ctx, f.clusterID, applied(deleted.ID, deleted.DesiredRevision))
	if got := f.deploymentStatus(t, replacement); got != genDb.DeploymentStatusBuilding {
		t.Fatalf("deletion ACK lost the pending replacement: %s", got)
	}
	report := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	report.ImageDigest = testImageDigest
	if err := server.recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), report); err != nil {
		t.Fatal(err)
	}
	if got := f.deploymentStatus(t, replacement); got != genDb.DeploymentStatusDeploying {
		t.Fatalf("built replacement status = %s", got)
	}
	sent := f.sendPending(t, server)
	if len(sent) != 1 || sent[0].GetApply() == nil {
		t.Fatalf("replacement applications = %v", sent)
	}
}

func TestPlacementEditsKeepAPendingBuild(t *testing.T) {
	t.Parallel()
	for _, edit := range []string{"add domain", "rename slug", "restart service"} {
		t.Run(edit, func(t *testing.T) {
			t.Parallel()
			f := newBuildFixture(t)
			serving := imageService()
			serving.Port = new(int32(8080))
			if _, err := createDeploymentWith(t, f.deployFixture, sameRegionSpec, serving); err != nil {
				t.Fatal(err)
			}
			f.finishRollouts(t)
			buildID := f.queued(t)
			response, err := deployService(t, f.deployFixture, &deploymentv1.ServiceDeploymentSpec{
				Port:  new(int32(8080)),
				Build: &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &buildID},
			})
			if err != nil {
				t.Fatal(err)
			}
			pending := uuid.MustParse(response.GetDeploymentId())
			switch edit {
			case "add domain":
				if err := newDomainClient(t, f.deployFixture).add(testDomain); err != nil {
					t.Fatal(err)
				}
			case "restart service":
				if err := restartResource(t, f.deployFixture, f.envID, "", genDb.ScopeWrite); err != nil {
					t.Fatal(err)
				}
			default:
				request := &resourcev1.UpdateResourceRequest{Slug: new(testNewSlug)}
				if err := updateKeys(t, f.deployFixture, request); err != nil {
					t.Fatal(err)
				}
			}
			if got := f.deploymentStatus(t, pending); got != genDb.DeploymentStatusBuilding {
				t.Fatalf("edited placement lost pending build: %s", got)
			}
			f.succeed(t, buildID)
			if got := f.deploymentStatus(t, pending); got != genDb.DeploymentStatusDeploying {
				t.Fatalf("built deployment: %s", got)
			}
			placed := f.placement(t, f.clusterID)
			if placed.DeploymentID == nil || *placed.DeploymentID != pending {
				t.Fatalf("placement = %+v", placed)
			}
		})
	}
}

func TestDeletingAPendingDeploymentPreventsItsBuildFromRestoringIt(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	buildID := f.queued(t)
	pending := deployBuild(t, f, buildID)
	server, ctx := f.deploymentWriter(t)
	if _, err := server.DeleteDeployment(
		ctx,
		&deploymentv1.DeleteDeploymentRequest{DeploymentId: pending.String()},
	); err != nil {
		t.Fatal(err)
	}
	if got := f.deploymentStatus(t, pending); got != genDb.DeploymentStatusCanceled {
		t.Fatalf("deleted deployment: %s", got)
	}
	f.succeed(t, buildID)
	if got := f.deploymentStatus(t, pending); got != genDb.DeploymentStatusCanceled {
		t.Fatalf("build restored deleted deployment: %s", got)
	}
	for _, message := range f.sendPending(t, f.agentServer()) {
		if message.GetApply() != nil {
			t.Fatalf("deleted deployment sent an application: %v", message)
		}
	}
}

func TestPendingBuildFinishKeepsAnUnacknowledgedDeletion(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"build failure", "deployment cancel"} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			f := newBuildFixture(t)
			first, err := createTestDeployment(t, f.deployFixture, sameRegionSpec)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.cancelDeployment(t, first.GetDeploymentId()); err != nil {
				t.Fatal(err)
			}
			deleted := f.placement(t, f.clusterID)
			buildID := f.queued(t)
			pending := deployBuild(t, f, buildID)
			if outcome == "build failure" {
				report := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_FAILED)
				if err := f.agentServer().
					recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), report); err != nil {
					t.Fatal(err)
				}
			} else if err := f.cancelDeployment(t, pending.String()); err != nil {
				t.Fatal(err)
			}
			sent := f.sendPending(t, f.agentServer())
			if len(sent) != 1 || sent[0].GetDelete().GetPlacementId() != deleted.ID.String() {
				t.Fatalf("lost outstanding deletion: %v", sent)
			}
			f.agentServer().recordApplied(f.ctx, f.clusterID, applied(deleted.ID, deleted.DesiredRevision))
			if got := f.count(t, "SELECT count(*) FROM placements WHERE resource_id=$1"); got != 0 {
				t.Fatalf("acknowledged tombstones = %d", got)
			}
		})
	}
}

func TestReplacingAPendingRegionKeepsItsHistoryOnAnotherWorker(t *testing.T) {
	t.Parallel()
	for _, waitingForDelete := range []bool{false, true} {
		t.Run(fmt.Sprintf("unacknowledged_delete=%v", waitingForDelete), func(t *testing.T) {
			t.Parallel()
			f := newBuildFixture(t)
			var deleted genDb.Placement
			if waitingForDelete {
				first, err := createTestDeployment(t, f.deployFixture, sameRegionSpec)
				if err != nil {
					t.Fatal(err)
				}
				if err := f.cancelDeployment(t, first.GetDeploymentId()); err != nil {
					t.Fatal(err)
				}
				deleted = f.placement(t, f.clusterID)
			}
			buildID := f.queued(t)
			pending := deployBuild(t, f, buildID)
			if _, err := f.pool.Exec(
				t.Context(),
				"UPDATE clusters SET is_active=false WHERE id=$1",
				f.clusterID,
			); err != nil {
				t.Fatal(err)
			}
			replacement, err := deployService(t, f.deployFixture, imageService())
			if err != nil {
				t.Fatal(err)
			}
			if p := f.placement(t, f.otherCluster); p.DeploymentID.String() != replacement.GetDeploymentId() {
				t.Fatalf("replacement = %+v", p)
			}
			history := f.getDeployment(t, pending.String()).GetPlacements()
			if len(history) != 1 || history[0].GetStatus() != deploymentv1.PlacementStatus_PLACEMENT_STATUS_CANCELED {
				t.Fatalf("pending region history = %v", history)
			}
			if status := f.row(t, buildID).Status; status != genDb.BuildStatusCanceled {
				t.Fatalf("superseded build = %s", status)
			}
			if waitingForDelete {
				retired := f.placement(t, f.clusterID)
				if !retired.DesiredDeleted || retired.DesiredRevision != deleted.DesiredRevision {
					t.Fatalf("changed outstanding deletion: before=%+v after=%+v", deleted, retired)
				}
				f.agentServer().recordApplied(f.ctx, f.clusterID, applied(deleted.ID, deleted.DesiredRevision))
				if n := f.count(t, "SELECT count(*) FROM placements WHERE resource_id=$1 AND desired_deleted"); n != 0 {
					t.Fatalf("acknowledged tombstones=%d", n)
				}
			}
		})
	}
}

func TestReplacingAPendingBuildOnAnotherWorkerKeepsTheNewBuild(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	olderBuild := f.queued(t)
	older := deployBuild(t, f, olderBuild)
	if _, err := f.pool.Exec(t.Context(), "UPDATE clusters SET is_active=false WHERE id=$1", f.clusterID); err != nil {
		t.Fatal(err)
	}
	newerBuild := olderBuild
	response, err := deployService(t, f.deployFixture, &deploymentv1.ServiceDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &newerBuild},
	})
	if err != nil {
		t.Fatal(err)
	}
	newer := uuid.MustParse(response.GetDeploymentId())
	if p := f.placement(t, f.otherCluster); p.PendingDeploymentID == nil || *p.PendingDeploymentID != newer {
		t.Fatalf("replacement pending placement = %+v", p)
	}
	if got := f.deploymentStatus(t, older); got != genDb.DeploymentStatusCanceled {
		t.Fatalf("older pending deployment = %s", got)
	}
	if got := f.row(t, olderBuild).Status; got != genDb.BuildStatusQueued {
		t.Fatalf("older build = %s", got)
	}
	f.succeed(t, newerBuild)
	if p := f.placement(t, f.otherCluster); p.DeploymentID == nil || *p.DeploymentID != newer {
		t.Fatalf("replacement placement = %+v", p)
	}
}

func TestDeletionAcknowledgementClearsTheOldPlacementsRuntimeFacts(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	first, err := createTestDeployment(t, f.deployFixture, sameRegionSpec)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.cancelDeployment(t, first.GetDeploymentId()); err != nil {
		t.Fatal(err)
	}
	deleted := f.placement(t, f.clusterID)
	const oldFacts = `UPDATE placements SET region_transition_to='RESOURCE_STATUS_UNAVAILABLE',
 region_transition_at=NOW(),status_updated_at=NOW(),problem_reason='old failure',restarted_at=NOW(),
 job_next_run_at=NOW(),job_held_deployment_ids=ARRAY[$2::uuid] WHERE id=$1`
	if _, err = f.pool.Exec(t.Context(), oldFacts, deleted.ID, first.GetDeploymentId()); err != nil {
		t.Fatal(err)
	}
	buildID := f.queued(t)
	deployBuild(t, f, buildID)
	f.agentServer().recordApplied(f.ctx, f.clusterID, applied(deleted.ID, deleted.DesiredRevision))
	retained := f.placement(t, f.clusterID)
	if retained.RegionTransitionTo != "" || retained.ProblemReason != "" {
		t.Fatalf("old diagnostic facts retained: %+v", retained)
	}
	if retained.RegionTransitionAt != nil || retained.StatusUpdatedAt != nil {
		t.Fatalf("old transition times retained: %+v", retained)
	}
	if retained.RestartedAt != nil || retained.JobNextRunAt != nil {
		t.Fatalf("old runtime times retained: %+v", retained)
	}
	if len(retained.JobHeldDeploymentIds) != 0 {
		t.Fatalf("old job references retained: %v", retained.JobHeldDeploymentIds)
	}
	f.succeed(t, buildID)
	payload, err := decodePlacement(f.placement(t, f.clusterID))
	if err != nil {
		t.Fatal(err)
	}
	if payload.AppSpec.RestartedAt != "" {
		t.Fatalf("replacement inherited restart time %q", payload.AppSpec.RestartedAt)
	}
}

// A deploy made while the build runs stores the build's tag, and the built image is pinned by digest.
func TestStoredSettingsDeployABuildThatSucceededAfterTheyWereSaved(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	buildID := f.queued(t)
	deployBuild(t, f, buildID)
	status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	status.ImageDigest = testImageDigest
	if err := f.agentServer().recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); err != nil {
		t.Fatal(err)
	}

	response, err := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId:    f.resourceID.String(),
		EnvironmentId: f.envID.String(),
		Regions:       []string{testRegion},
	})
	if err != nil {
		t.Fatal(err)
	}
	image := desiredPayload(t, f.deployFixture).AppSpec.ServiceSpec.Deployment.Image
	if !strings.HasSuffix(image, "@"+testImageDigest) {
		t.Errorf("deployment %s runs %s, want the built digest", response.GetDeploymentId(), image)
	}
}
