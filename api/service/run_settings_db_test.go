package service

import (
	"maps"
	"slices"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/pkg/converter"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	pinnedTestImage = "index.docker.io/library/nginx:1.27@" + testDigest
	rolledBackValue = "rolled-back"
	deployedValue   = "deployed"
	reportCommand   = "/bin/report"
)

// storedRunOf is the run settings stored for a resource in an environment.
func storedRunOf(t *testing.T, f *deployFixture, resourceID, environmentID uuid.UUID) *resourcev1.RunSettings {
	t.Helper()
	res, err := f.queries.GetResourceByID(t.Context(), resourceID)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := converter.DeserializeResourceSpec(
		testResourceConfiguration(t, f.queries, resourceID, environmentID).Spec, res.Type,
	)
	if err != nil {
		t.Fatal(err)
	}
	return storedRun(spec)
}

// wantRun checks the stored run settings of a deploy of the test image.
func wantRun(t *testing.T, got *resourcev1.RunSettings, env map[string]string, command []string) {
	t.Helper()
	if got.GetBuild().GetImage() != pinnedTestImage || got.GetBuild().GetType() != buildSourceTypeImage {
		t.Fatalf("stored build = %v, want image %s", got.GetBuild(), pinnedTestImage)
	}
	if len(got.GetBuild().GetEntrypoint()) > 0 || len(got.GetBuild().GetCmd()) > 0 {
		t.Fatalf("stored build keeps the image config: %v", got.GetBuild())
	}
	if !maps.Equal(got.GetEnv(), env) {
		t.Fatalf("stored env = %v, want %v", got.GetEnv(), env)
	}
	if !slices.Equal(got.GetCommand(), command) {
		t.Fatalf("stored command = %v, want %v", got.GetCommand(), command)
	}
}

func TestDeployStoresWhatItRunsAsWritten(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	provider := newTestKeyProvider(t, "k1")
	f.storeSecret(t, provider, databaseURLName, stripeValue)
	service := imageService()
	service.Env = secretEnvOf([]string{databaseURLName})
	service.Env[buildModeKey] = releaseMode
	service.Command = []string{"/bin/server"}
	service.Args = []string{"--port", "8080"}
	seedDeployment(t, f, sameRegionSpec)
	if _, err := deployRequest(t, f, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Regions: []string{testRegion},
		Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}},
	}, f.workspaceReadScopes(t)...); err != nil {
		t.Fatal(err)
	}

	got := storedRunOf(t, f, f.resourceID, f.envID)
	wantRun(t, got, service.GetEnv(), service.GetCommand())
	if !slices.Equal(got.GetArgs(), service.GetArgs()) {
		t.Fatalf("stored args = %v, want %v", got.GetArgs(), service.GetArgs())
	}
}

func TestRollbackStoresTheSnapshotItDeploys(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	first := imageService()
	first.Env = map[string]string{buildModeKey: rolledBackValue}
	created, err := createDeploymentWith(t, f, sameRegionSpec, first)
	if err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	second := imageService()
	second.Env = map[string]string{buildModeKey: deployedValue}
	if _, err = deployService(t, f, second); err != nil {
		t.Fatal(err)
	}
	wantRun(t, storedRunOf(t, f, f.resourceID, f.envID), second.GetEnv(), nil)

	if _, err = deployRequest(t, f, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
		Trigger:            deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_ROLLBACK,
		SourceDeploymentId: created.GetDeploymentId(),
	}); err != nil {
		t.Fatal(err)
	}
	wantRun(t, storedRunOf(t, f, f.resourceID, f.envID), first.GetEnv(), nil)
}

func TestGetResourceEnvReadsTheStoredVariablesWhereNothingRuns(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	service := imageService()
	service.Env = map[string]string{buildModeKey: releaseMode}
	created, err := createDeploymentWith(t, f, sameRegionSpec, service)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.cancelDeployment(t, created.GetDeploymentId()); err != nil {
		t.Fatal(err)
	}
	if active := f.activeDeployments(t, f.envID); len(active) != 0 {
		t.Fatalf("live placements after the cancel = %v, want none", active)
	}

	got, err := getResourceEnv(t, f, f.resourceID, f.envID)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got.GetEnv(), service.GetEnv()) {
		t.Fatalf("env = %v, want the stored %v", got.GetEnv(), service.GetEnv())
	}
}

func TestJobDeployStoresItsRunSettingsAndASettingsEditKeepsThem(t *testing.T) {
	t.Parallel()
	f := newJobFixture(t, testJobSchedule)
	f.deployJob(t, &deploymentv1.JobDeploymentSpec{
		Build:   &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
		Env:     map[string]string{buildModeKey: releaseMode},
		Command: []string{reportCommand},
	})
	env := map[string]string{buildModeKey: releaseMode}
	wantRun(t, storedRunOf(t, f.deployFixture, f.resourceID, f.envID), env, []string{reportCommand})

	f.updateSettings(t, func(spec *resourcev1.JobSpec) {
		spec.Schedule = testNightlySchedule
		spec.Run = &resourcev1.RunSettings{Env: map[string]string{"IGNORED": "1"}}
	})
	wantRun(t, storedRunOf(t, f.deployFixture, f.resourceID, f.envID), env, []string{reportCommand})
}

func TestCreateResourceRefusesRunSettings(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	server := NewResourceServer(f.pool, f.queries, testServiceDefaults(), testClusterSilentAfter,
		nil, nil, nil, nil)
	_, _, err := server.newResourceSpec(&resourcev1.CreateResourceRequest{
		Type: resourcev1.ResourceType_RESOURCE_TYPE_SERVICE,
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Service{Service: &resourcev1.ServiceSpec{
			Run: &resourcev1.RunSettings{Env: map[string]string{buildModeKey: releaseMode}},
		}}},
	})
	wantCode(t, err, connect.CodeInvalidArgument)
}

func TestApplyStoresTheFilesVariables(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	file := planFileHeader + applyFileWorker
	if _, err := applyFile(t, f, file, applyOptions{revision: f.revision(t, f.envID)}, f.applyScopes(t)); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	worker, _ := f.resourceByName(t, applyWorker)
	got := storedRunOf(t, f, worker.ID, f.envID)
	if want := map[string]string{workerLogLevelKey: workerLogLevelValue}; !maps.Equal(got.GetEnv(), want) {
		t.Fatalf("stored env = %v, want %v", got.GetEnv(), want)
	}
	if got.GetBuild().GetImage() == "" {
		t.Fatalf("stored build = %v, want the file's pinned image", got.GetBuild())
	}
}
