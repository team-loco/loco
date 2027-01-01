package service

import (
	"encoding/json"
	"strings"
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
func saveEnv(t *testing.T, f *deployFixture) {
	t.Helper()
	before := storedRunOf(t, f, f.resourceID, f.envID).GetBuild()
	env := map[string]string{buildModeKey: deployedValue}
	if err := saveRun(t, f, f.envID, &resourcev1.RunSettings{Env: env}); err != nil {
		t.Fatalf("save variables: %v", err)
	}
	stored := storedRunOf(t, f, f.resourceID, f.envID)
	if !proto.Equal(stored.GetBuild(), before) || stored.GetEnv()[buildModeKey] != deployedValue {
		t.Fatalf("stored run = %v, want %s=%s beside build %v", stored, buildModeKey, deployedValue, before)
	}
	updates := resourceUpdates(t, f)
	if change := updates[len(updates)-1]["image"]; change.Before != change.After {
		t.Fatalf("audit records an image change: %v", change)
	}
}

// refuseDeployWithoutSpec checks a deploy of the stored settings is refused while their build is unusable.
func refuseDeployWithoutSpec(t *testing.T, f *deployFixture) {
	t.Helper()
	_, err := deployRequest(t, f, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Regions: []string{testRegion},
	})
	wantCode(t, err, connect.CodeFailedPrecondition)
}

func TestSavingVariablesAfterADeadBuildRollsOutTheRunningImage(t *testing.T) {
	t.Parallel()
	endIn := func(phase agentv1.BuildPhase) func(*testing.T, *buildFixture) {
		return func(t *testing.T, f *buildFixture) {
			t.Helper()
			failBuildDeploy(t, f, phase)
		}
	}
	for name, end := range map[string]func(*testing.T, *buildFixture){
		"failed build":   endIn(agentv1.BuildPhase_BUILD_PHASE_FAILED),
		"canceled build": endIn(agentv1.BuildPhase_BUILD_PHASE_CANCELED),
		"deleted image": func(t *testing.T, f *buildFixture) {
			t.Helper()
			buildID := failBuildDeploy(t, f, agentv1.BuildPhase_BUILD_PHASE_FAILED)
			// A build that succeeded, which nothing runs, and whose image retention deleted.
			if _, err := f.pool.Exec(t.Context(), `UPDATE builds SET status = 'succeeded', image_digest = $2,
image_deletion_started_at = now(), image_deleted_at = now() WHERE id = $1`, buildID, testDigest); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBuildFixture(t)
			imageDeployment(t, f.deployFixture)
			f.finishRollouts(t)
			running := placedService(t, f.deployFixture, f.clusterID).Image
			end(t, f)

			saveEnv(t, f.deployFixture)

			placed := placedService(t, f.deployFixture, f.clusterID)
			if placed.Image != running || placed.Env[buildModeKey] != deployedValue {
				t.Fatalf("placed image %s and env %v, want %s with the saved value", placed.Image, placed.Env, running)
			}
			refuseDeployWithoutSpec(t, f.deployFixture)
		})
	}
}

func TestSavingAJobsVariablesAfterADeadBuildRollsOutTheRunningImage(t *testing.T) {
	t.Parallel()
	job := newJobFixture(t, testJobSchedule)
	job.finishRollouts(t)
	running := job.jobSpec(t).Container.Image
	f := buildFixtureFor(t, job.deployFixture)
	buildID := f.queued(t)
	job.deployJob(t, &deploymentv1.JobDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &buildID},
	})
	status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_FAILED)
	if err := f.agentServer().recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); err != nil {
		t.Fatal(err)
	}

	saveEnv(t, job.deployFixture)

	placed := job.jobSpec(t).Container
	if placed.Image != running || placed.Env[buildModeKey] != deployedValue {
		t.Fatalf("placed image %s and env %v, want %s with the saved value", placed.Image, placed.Env, running)
	}
}

func TestSavingVariablesAfterASucceededBuildRollsOutItsDigest(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	buildID := f.queued(t)
	deployBuild(t, f, buildID)
	status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	status.ImageDigest = testImageDigest
	if err := f.agentServer().recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); err != nil {
		t.Fatal(err)
	}

	saveEnv(t, f.deployFixture)

	placed := placedService(t, f.deployFixture, f.clusterID)
	if !strings.HasSuffix(placed.Image, "@"+testImageDigest) || placed.Env[buildModeKey] != deployedValue {
		t.Fatalf("placed image %s and env %v, want the built digest with the saved value", placed.Image, placed.Env)
	}
}

func TestSavingVariablesAfterAFailedFirstBuildStoresThem(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	failBuildDeploy(t, f, agentv1.BuildPhase_BUILD_PHASE_FAILED)
	deployments := f.count(t, resourceDeploymentsQuery)

	saveEnv(t, f.deployFixture)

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

	saveEnv(t, f.deployFixture)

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
