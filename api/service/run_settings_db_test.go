package service

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

const (
	pinnedTestImage = "index.docker.io/library/nginx:1.27@" + testDigest
	rolledBackValue = "rolled-back"
	deployedValue   = "deployed"
	reportCommand   = "/bin/report"
	editedLogLevel  = "debug"
)

// storedRunOf is the run settings stored for a resource in an environment.
func storedRunOf(t *testing.T, f *deployFixture, resourceID, environmentID uuid.UUID) *resourcev1.RunSettings {
	t.Helper()
	run, err := storedRun(t.Context(), f.queries, resourceID, environmentID)
	if err != nil {
		t.Fatal(err)
	}
	return run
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
	service.Command = []string{serverCommand}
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
	stored := string(testResourceConfiguration(t, f.queries, f.resourceID, f.envID).Run)
	if strings.Contains(stored, stripeValue) || !strings.Contains(stored, "secrets.DATABASE_URL") {
		t.Fatalf("stored run settings = %s, want the secret reference and never its value", stored)
	}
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
	})
	wantRun(t, storedRunOf(t, f.deployFixture, f.resourceID, f.envID), env, []string{reportCommand})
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
	if got.GetBuild().GetImage() != pinnedTestImage {
		t.Fatalf("stored build = %v, want the file's image pinned as %s", got.GetBuild(), pinnedTestImage)
	}
}

// deployEnv deploys the test image with one variable set to value and returns the deployment.
func deployEnv(t *testing.T, f *deployFixture, value string) string {
	t.Helper()
	service := imageService()
	service.Env = map[string]string{buildModeKey: value}
	created, err := deployService(t, f, service)
	if err != nil {
		t.Fatal(err)
	}
	return created.GetDeploymentId()
}

func runRevision(t *testing.T, f *deployFixture) int64 {
	t.Helper()
	return testResourceConfiguration(t, f.queries, f.resourceID, f.envID).RunRevision
}

func TestRedeployStoresTheSnapshotItDeploys(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	first := deployEnv(t, f, rolledBackValue)
	f.finishRollouts(t)
	deployEnv(t, f, deployedValue)

	if _, err := deployRequest(t, f, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
		Trigger:            deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_REDEPLOY,
		SourceDeploymentId: first,
	}); err != nil {
		t.Fatal(err)
	}
	wantRun(t, storedRunOf(t, f, f.resourceID, f.envID), map[string]string{buildModeKey: rolledBackValue}, nil)
}

func TestCancelWithRollbackLeavesTheStoredRunSettings(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	_, second, worker, _ := twoRegionRollout(t, f)
	saved := proto.CloneOf(storedRunOf(t, f, worker.ID, f.envID))
	saved.Env = map[string]string{workerLogLevelKey: deployedValue}
	if err := recordRunSettings(t.Context(), f.queries, worker.ID, f.envID, saved); err != nil {
		t.Fatal(err)
	}
	before := testResourceConfiguration(t, f.queries, worker.ID, f.envID).RunRevision

	if rollbacks := f.cancelWithRollback(t, second); len(rollbacks) != 1 {
		t.Fatalf("rollbacks = %v, want one", rollbacks)
	}
	if got := storedRunOf(t, f, worker.ID, f.envID); !proto.Equal(got, saved) {
		t.Fatalf("stored run settings after the cancel = %v, want %v", got, saved)
	}
	if after := testResourceConfiguration(t, f.queries, worker.ID, f.envID).RunRevision; after != before {
		t.Fatalf("run revision %d -> %d, want unchanged", before, after)
	}
}

// editRequest edits the deployment base to run service and stores what paths name.
func editRequest(
	f *deployFixture,
	base string,
	service *deploymentv1.ServiceDeploymentSpec,
	paths ...string,
) *deploymentv1.CreateDeploymentRequest {
	return &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Regions: []string{testRegion},
		Spec:             &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}},
		BaseDeploymentId: base, SaveMask: &fieldmaskpb.FieldMask{Paths: paths},
	}
}

func TestAnEditStoresOnlyWhatItNames(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	running := deployEnv(t, f, rolledBackValue)
	f.finishRollouts(t)
	if err := f.cancelDeployment(t, deployEnv(t, f, deployedValue)); err != nil {
		t.Fatal(err)
	}
	saved := map[string]string{buildModeKey: deployedValue}
	wantRun(t, storedRunOf(t, f, f.resourceID, f.envID), saved, nil)

	service := imageService()
	service.Env = map[string]string{buildModeKey: rolledBackValue}
	service.Command = []string{serverCommand}
	service.Port = new(int32(9090))
	port := f.savedService(t).GetRouting().GetPort()
	created, err := deployRequest(t, f, editRequest(f, running, service, "command"))
	if err != nil {
		t.Fatal(err)
	}
	ran := f.getDeployment(t, created.GetDeploymentId()).GetSpec().GetService()
	if !maps.Equal(ran.GetEnv(), service.GetEnv()) || ran.GetPort() != service.GetPort() {
		t.Fatalf("deployed env %v and port %d, want the request's", ran.GetEnv(), ran.GetPort())
	}
	wantRun(t, storedRunOf(t, f, f.resourceID, f.envID), saved, service.GetCommand())
	if got := f.savedService(t).GetRouting().GetPort(); got != port {
		t.Fatalf("stored port = %d, want the unnamed %d", got, port)
	}

	service.Command = nil
	if _, err = deployRequest(t, f, editRequest(f, created.GetDeploymentId(), service, "command", "port")); err != nil {
		t.Fatal(err)
	}
	wantRun(t, storedRunOf(t, f, f.resourceID, f.envID), saved, nil)
	if got := f.savedService(t).GetRouting().GetPort(); got != service.GetPort() {
		t.Fatalf("stored port = %d, want %d", got, service.GetPort())
	}
}

func TestAnEditOfAReplacedDeploymentIsRefused(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	loaded := deployEnv(t, f, rolledBackValue)
	f.finishRollouts(t)
	newer := deployEnv(t, f, deployedValue)

	_, err := deployRequest(t, f, editRequest(f, loaded, imageService(), "port"))
	if !errors.Is(err, errBaseDeploymentMoved) {
		t.Fatalf("edit of a replaced deployment: %v, want %v", err, errBaseDeploymentMoved)
	}
	if live := f.liveDeployment(t).String(); live != newer {
		t.Fatalf("live deployment = %s, want %s", live, newer)
	}
	wantRun(t, storedRunOf(t, f, f.resourceID, f.envID), map[string]string{buildModeKey: deployedValue}, nil)
}

func TestAnEditRepeatedWithItsKeyReturnsItsDeployment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	edit := editRequest(f, deployEnv(t, f, rolledBackValue), imageService(), "port")
	edit.IdempotencyKey = "edit-1"
	first, err := deployRequest(t, f, edit)
	if err != nil {
		t.Fatal(err)
	}
	if live := f.liveDeployment(t).String(); live != first.GetDeploymentId() {
		t.Fatalf("live deployment = %s, want the edit %s", live, first.GetDeploymentId())
	}
	second, err := deployRequest(t, f, edit)
	if err != nil {
		t.Fatalf("repeated edit: %v", err)
	}
	if second.GetDeploymentId() != first.GetDeploymentId() {
		t.Fatalf("repeated edit returned %s, want %s", second.GetDeploymentId(), first.GetDeploymentId())
	}
}

func TestAJobEditStoresOnlyWhatItNamesAndRefusesAReplacedBase(t *testing.T) {
	t.Parallel()
	f := newJobFixture(t, testJobSchedule)
	saved := map[string]string{buildModeKey: deployedValue}
	run := storedRunOf(t, f.deployFixture, f.resourceID, f.envID)
	run.Env = saved
	if err := recordRunSettings(t.Context(), f.queries, f.resourceID, f.envID, run); err != nil {
		t.Fatal(err)
	}
	base := f.liveDeployment(t).String()
	job := &deploymentv1.JobDeploymentSpec{
		Build:   &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
		Env:     map[string]string{buildModeKey: rolledBackValue},
		Command: []string{serverCommand},
	}
	edit := editRequest(f.deployFixture, base, nil, "command")
	edit.Spec = &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Job{Job: job}}
	created, err := deployRequest(t, f.deployFixture, edit, f.workspaceScopes...)
	if err != nil {
		t.Fatal(err)
	}
	ran := f.getDeployment(t, created.GetDeploymentId()).GetSpec().GetJob()
	if !maps.Equal(ran.GetEnv(), job.GetEnv()) {
		t.Fatalf("deployed env %v, want the request's %v", ran.GetEnv(), job.GetEnv())
	}
	wantRun(t, storedRunOf(t, f.deployFixture, f.resourceID, f.envID), saved, job.GetCommand())

	_, err = deployRequest(t, f.deployFixture, edit, f.workspaceScopes...)
	if !errors.Is(err, errBaseDeploymentMoved) {
		t.Fatalf("edit of a replaced job deployment: %v, want %v", err, errBaseDeploymentMoved)
	}
	if live := f.liveDeployment(t).String(); live != created.GetDeploymentId() {
		t.Fatalf("live deployment = %s, want %s", live, created.GetDeploymentId())
	}
}

func TestRegionRolloutLeavesTheStoredRunSettings(t *testing.T) {
	t.Parallel()
	f := prepareRegionSave(t, true)
	deployEnv(t, f, deployedValue)
	f.finishRollouts(t)
	saved := &resourcev1.RunSettings{Build: storedRunOf(t, f, f.resourceID, f.envID).GetBuild(),
		Env: map[string]string{buildModeKey: rolledBackValue}}
	if err := recordRunSettings(t.Context(), f.queries, f.resourceID, f.envID, saved); err != nil {
		t.Fatal(err)
	}
	deployments := f.count(t, `SELECT count(*) FROM deployments WHERE resource_id = $1`)
	before := runRevision(t, f)

	targets, revision := regionTargets(t, f)
	targets[otherRegion] = proto.CloneOf(targets[testRegion])
	if err := updateResourceRegions(t, f, targets, revision); err != nil {
		t.Fatal(err)
	}
	if after := f.count(t, `SELECT count(*) FROM deployments WHERE resource_id = $1`); after == deployments {
		t.Fatal("the region edit rolled nothing out")
	}
	if got := storedRunOf(t, f, f.resourceID, f.envID); !proto.Equal(got, saved) {
		t.Fatalf("stored run settings after a region rollout = %v, want %v", got, saved)
	}
	if after := runRevision(t, f); after != before {
		t.Fatalf("run revision %d -> %d, want unchanged", before, after)
	}
}

func TestADeployLeavesOpenSettingsFormsValid(t *testing.T) {
	t.Parallel()
	f := prepareRegionSave(t, true)
	deployEnv(t, f, rolledBackValue)
	f.finishRollouts(t)
	targets, revision := regionTargets(t, f)
	before := runRevision(t, f)

	deployEnv(t, f, deployedValue)
	if after := runRevision(t, f); after <= before {
		t.Fatalf("run revision %d -> %d, want it to move with the variables", before, after)
	}
	if _, now := regionTargets(t, f); now != revision {
		t.Fatalf("revision %d -> %d after a deploy, want unchanged", revision, now)
	}
	targets[otherRegion] = proto.CloneOf(targets[testRegion])
	if err := updateResourceRegions(t, f, targets, revision); err != nil {
		t.Fatalf("region save with the revision loaded before the deploy: %v", err)
	}
}

func TestGetResourceEnvWithoutSettingsInTheEnvironmentIsEmpty(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	staging := f.addStagingEnvironment(t)
	if _, err := f.queries.GetResourceEnvironment(t.Context(), genDb.GetResourceEnvironmentParams{
		ResourceID: f.resourceID, EnvironmentID: staging,
	}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("settings in staging: %v, want none", err)
	}
	got, err := getResourceEnv(t, f, f.resourceID, staging)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.GetEnv()) != 0 {
		t.Fatalf("env = %v, want none", got.GetEnv())
	}
}

const applyFileSourceWithEnv = `  worker:
    dockerfile: build/Dockerfile
    port: 8080
    env: { LOG_LEVEL: %s }
    regions:
      us-ca-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }
`

func TestApplyThatDeploysNothingStoresTheFilesVariables(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	for _, level := range []string{workerLogLevelValue, editedLogLevel} {
		resp := applyOK(t, f, planFileHeader+fmt.Sprintf(applyFileSourceWithEnv, level), applyOptions{})
		if len(resp.GetDeployments()) != 0 {
			t.Fatalf("apply = %v, want no deployments", resp)
		}
		worker, _ := f.resourceByName(t, applyWorker)
		got := storedRunOf(t, f, worker.ID, f.envID)
		if want := map[string]string{workerLogLevelKey: level}; !maps.Equal(got.GetEnv(), want) {
			t.Fatalf("stored env = %v, want %v", got.GetEnv(), want)
		}
		if got.GetBuild() != nil {
			t.Fatalf("stored build = %v, want none before the first build", got.GetBuild())
		}
	}
}

func TestApplyStoresOneRunRevisionPerDeploy(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	applyOK(t, f, planFileHeader+applyFileWorker, applyOptions{})
	worker, _ := f.resourceByName(t, applyWorker)
	before := testResourceConfiguration(t, f.queries, worker.ID, f.envID).RunRevision

	edited := strings.Replace(applyFileWorker, "LOG_LEVEL: info", "LOG_LEVEL: "+editedLogLevel, 1)
	if resp := applyOK(t, f, planFileHeader+edited, applyOptions{}); len(resp.GetDeployments()) != 1 {
		t.Fatalf("apply = %v, want one deployment", resp)
	}
	if after := testResourceConfiguration(t, f.queries, worker.ID, f.envID).RunRevision; after != before+1 {
		t.Fatalf("run revision %d -> %d, want one write", before, after)
	}
}

func TestPushDeployStoresTheNewBuild(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	if code := f.push(t, pushPayload("refs/heads/main")); code != http.StatusAccepted {
		t.Fatalf("push answered %d", code)
	}
	f.work(t)
	builds := f.pushBuilds(t)
	if len(builds) != 1 {
		t.Fatalf("builds = %d, want 1", len(builds))
	}
	got := storedRunOf(t, f.deployFixture, f.resourceID, f.envID).GetBuild()
	if got.GetType() != buildSourceTypeDockerfile || got.GetBuildId() != builds[0].ID.String() {
		t.Fatalf("stored build = %v, want build %s", got, builds[0].ID)
	}
}

func TestOnlyGetResourceReturnsTheRunSettings(t *testing.T) {
	t.Parallel()
	f := newResourceStatusFixture(t)
	f.deployProduction(t, 1)
	run := &resourcev1.RunSettings{Env: map[string]string{buildModeKey: releaseMode}}
	if err := recordRunSettings(t.Context(), f.queries, f.resourceID, f.envID, run); err != nil {
		t.Fatal(err)
	}

	got, err := f.server().GetResource(f.ctx, &resourcev1.GetResourceRequest{
		Key: &resourcev1.GetResourceRequest_ResourceId{ResourceId: f.resourceID.String()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if env := got.GetResource().GetEnvironments()[0].GetRun().GetEnv(); !maps.Equal(env, run.GetEnv()) {
		t.Fatalf("GetResource run env = %v, want %v", env, run.GetEnv())
	}
	listed, err := f.server().ListWorkspaceResources(f.ctx, &resourcev1.ListWorkspaceResourcesRequest{
		WorkspaceId: f.workspaceID.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, resource := range listed.GetResources() {
		for _, environment := range resource.GetEnvironments() {
			if environment.GetRun() != nil {
				t.Fatalf("listed %s carries run settings %v", resource.GetSlug(), environment.GetRun())
			}
		}
	}
}

func TestAddResourceCopiesTheSecretsTheStoredVariablesRead(t *testing.T) {
	t.Parallel()
	f := newCopyFixture(t)
	saved := proto.CloneOf(storedRunOf(t, f.deployFixture, f.resourceID, f.envID))
	saved.Env = secretEnvOf([]string{copyUnreadSecret})
	if err := recordRunSettings(t.Context(), f.queries, f.resourceID, f.envID, saved); err != nil {
		t.Fatal(err)
	}
	if err := f.add(t, f.tenant.owner(t)); err != nil {
		t.Fatal(err)
	}
	got := f.secrets(t, f.staging)
	if _, copied := got[copyUnreadSecret]; !copied {
		t.Fatalf("staging secrets = %v, want %s, which the stored variables read", got, copyUnreadSecret)
	}
	if _, copied := got[databaseURLName]; copied {
		t.Fatalf("staging secrets = %v, want no %s, which only the deployment reads", got, databaseURLName)
	}
	if run := storedRunOf(t, f.deployFixture, f.resourceID, f.staging); !proto.Equal(run, saved) {
		t.Fatalf("staging run settings = %v, want the copied %v", run, saved)
	}
}

func TestApplyThatDisablesAServiceKeepsItsStoredSettings(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	applyOK(t, f, planFileHeader+applyFileWorker, applyOptions{})
	worker, _ := f.resourceByName(t, applyWorker)
	before := storedRunOf(t, f, worker.ID, f.envID)
	revision := testResourceConfiguration(t, f.queries, worker.ID, f.envID).RunRevision

	disabled := planFileHeader + applyFileWorker + "    environments:\n      prod:\n        enabled: false\n"
	applyOK(t, f, disabled, applyOptions{confirmDestructive: true})
	if got := storedRunOf(t, f, worker.ID, f.envID); !proto.Equal(got, before) {
		t.Fatalf("stored run settings after disabling = %v, want them kept as %v", got, before)
	}
	if after := testResourceConfiguration(t, f.queries, worker.ID, f.envID).RunRevision; after != revision {
		t.Fatalf("run revision %d -> %d, want unchanged", revision, after)
	}
}

func TestAddResourceRefusesVariablesChangedAfterTheSecretsWerePrepared(t *testing.T) {
	t.Parallel()
	f := newCopyFixture(t)
	source, err := f.queries.GetEnvironmentByID(t.Context(), f.envID)
	if err != nil {
		t.Fatal(err)
	}
	target, err := f.queries.GetEnvironmentByID(t.Context(), f.staging)
	if err != nil {
		t.Fatal(err)
	}
	c := settingsCopy{resource: &f.resourceID, source: source, target: target, auditID: uuid.Must(uuid.NewV7())}
	if c.secrets, err = prepareSecretCopy(t.Context(), f.queries, f.provider, c, false); err != nil {
		t.Fatal(err)
	}
	defer c.secrets.zero()
	changed := proto.CloneOf(storedRunOf(t, f.deployFixture, f.resourceID, f.envID))
	changed.Env[copyUnreadSecret] = secretEnvOf([]string{copyUnreadSecret})[copyUnreadSecret]
	if err = recordRunSettings(t.Context(), f.queries, f.resourceID, f.envID, changed); err != nil {
		t.Fatal(err)
	}

	err = withTx(t.Context(), f.pool, func(qtx *genDb.Queries) error {
		revision, lockErr := lockEnvironment(t.Context(), qtx, f.staging)
		if lockErr != nil {
			return lockErr
		}
		_, copyErr := copySettings(t.Context(), qtx, limits.Defaults(), c, revision)
		return copyErr
	})
	wantCode(t, err, errCopyVariablesChanged.Code())
	if n := countRows(
		t,
		f.pool,
		`SELECT count(*) FROM resource_environments WHERE environment_id = $1`,
		f.staging,
	); n != 0 {
		t.Fatalf("the refused copy left %d settings rows in staging", n)
	}
	if got := f.secrets(t, f.staging); len(got) != 1 {
		t.Fatalf("staging secrets after the refused copy = %v, want only its own", got)
	}
	if err = f.add(t, f.tenant.owner(t)); err != nil {
		t.Fatalf("a retried copy: %v", err)
	}
	if got := f.secrets(t, f.staging); got[copyUnreadSecret] != "unread" {
		t.Fatalf("staging secrets after the retry = %v, want %s copied", got, copyUnreadSecret)
	}
}
