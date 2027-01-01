package service

import (
	"encoding/json"
	"testing"

	"connectrpc.com/connect/v2"

	"github.com/google/uuid"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
	"google.golang.org/protobuf/proto"
)

// failBuildDeploy deploys a build to the test region and ends the build in phase.
func failBuildDeploy(t *testing.T, f *buildFixture, phase agentv1.BuildPhase) string {
	t.Helper()
	buildID := f.queued(t)
	if _, err := deployService(t, f.deployFixture, &deploymentv1.ServiceDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &buildID},
	}); err != nil {
		t.Fatal(err)
	}
	status := buildStatus(buildID, phase)
	if err := f.agentServer().recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); err != nil {
		t.Fatal(err)
	}
	return buildID
}

func placedService(t *testing.T, f *deployFixture, clusterID uuid.UUID) loco.ServiceDeploymentSpec {
	t.Helper()
	var payload loco.PlacementPayload
	if err := json.Unmarshal(f.placement(t, clusterID).DesiredSpec, &payload); err != nil {
		t.Fatalf("decode desired spec: %v", err)
	}
	return *payload.AppSpec.ServiceSpec.Deployment
}

// saveEnv saves variables alone and checks they are stored beside the unchanged build, with no
// image change in the audit log.
func saveEnv(t *testing.T, f *deployFixture, value string) {
	t.Helper()
	before := storedRunOf(t, f, f.resourceID, f.envID).GetBuild()
	env := map[string]string{buildModeKey: value}
	if err := saveRun(t, f, f.envID, &resourcev1.RunSettings{Env: env}); err != nil {
		t.Fatalf("save variables: %v", err)
	}
	stored := storedRunOf(t, f, f.resourceID, f.envID)
	if !proto.Equal(stored.GetBuild(), before) || stored.GetEnv()[buildModeKey] != value {
		t.Fatalf("stored run = %v, want %s=%s beside build %v", stored, buildModeKey, value, before)
	}
	updates := resourceUpdates(t, f)
	if change := updates[len(updates)-1]["image"]; change.Before != change.After {
		t.Fatalf("audit records an image change: %v", change)
	}
}

func TestSavingVariablesAfterADeadBuildRollsOutTheRunningImage(t *testing.T) {
	t.Parallel()
	for _, phase := range []agentv1.BuildPhase{
		agentv1.BuildPhase_BUILD_PHASE_FAILED,
		agentv1.BuildPhase_BUILD_PHASE_CANCELED,
	} {
		t.Run(phase.String(), func(t *testing.T) {
			f := newBuildFixture(t)
			imageDeployment(t, f.deployFixture)
			f.finishRollouts(t)
			running := placedService(t, f.deployFixture, f.clusterID).Image
			failBuildDeploy(t, f, phase)

			saveEnv(t, f.deployFixture, deployedValue)

			placed := placedService(t, f.deployFixture, f.clusterID)
			if placed.Image != running || placed.Env[buildModeKey] != deployedValue {
				t.Fatalf("placed image %s and env %v, want %s with the saved value", placed.Image, placed.Env, running)
			}
		})
	}
}

func TestSavingVariablesAfterAFailedFirstBuildStoresThem(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	failBuildDeploy(t, f, agentv1.BuildPhase_BUILD_PHASE_FAILED)
	deployments := f.count(t, resourceDeploymentsQuery)

	saveEnv(t, f.deployFixture, deployedValue)

	if n := f.count(t, resourceDeploymentsQuery); n != deployments {
		t.Fatalf("deployments %d -> %d, want the save to only store", deployments, n)
	}
}

func TestSavingVariablesAfterADeadBuildKeepsEachRegionsImage(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.addRegionCluster(t)
	var second uuid.UUID
	const clusterIn = `SELECT id FROM clusters WHERE region = $1`
	if err := f.pool.QueryRow(t.Context(), clusterIn, statusSecondRegion).Scan(&second); err != nil {
		t.Fatal(err)
	}
	seedDeployment(t, f.deployFixture, domainsTwoRegionSpec)
	for region, image := range map[string]string{testRegion: testPublicImage, statusSecondRegion: "redis:7"} {
		service := imageService()
		service.Build.Image = image
		if _, err := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
			ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Regions: []string{region},
			Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}},
		}); err != nil {
			t.Fatal(err)
		}
		f.finishRollouts(t)
	}
	first := placedService(t, f.deployFixture, f.clusterID).Image
	other := placedService(t, f.deployFixture, second).Image
	if first == other {
		t.Fatalf("both regions run %s", first)
	}
	failBuildDeploy(t, f, agentv1.BuildPhase_BUILD_PHASE_FAILED)

	saveEnv(t, f.deployFixture, deployedValue)

	for cluster, image := range map[uuid.UUID]string{f.clusterID: first, second: other} {
		placed := placedService(t, f.deployFixture, cluster)
		if placed.Image != image || placed.Env[buildModeKey] != deployedValue {
			t.Fatalf("placed %s and env %v, want %s with the saved value", placed.Image, placed.Env, image)
		}
	}
}

func TestSavingADeadBuildIsRefused(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	imageDeployment(t, f.deployFixture)
	f.finishRollouts(t)
	buildID := failBuildDeploy(t, f, agentv1.BuildPhase_BUILD_PHASE_FAILED)

	err := saveRun(t, f.deployFixture, f.envID, &resourcev1.RunSettings{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &buildID},
	})
	wantCode(t, err, connect.CodeFailedPrecondition)
}
