package service

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/reqctx"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	"google.golang.org/protobuf/proto"
)

// saveRun saves run settings for the fixture's resource in an environment through UpdateResource,
// at the run revision the environment holds now.
func saveRun(t *testing.T, f *deployFixture, environmentID uuid.UUID, run *resourcev1.RunSettings) error {
	t.Helper()
	revision := testResourceConfiguration(t, f.queries, f.resourceID, environmentID).RunRevision
	return saveRunAt(t, f, environmentID, run, revision)
}

func saveRunAt(
	t *testing.T,
	f *deployFixture,
	environmentID uuid.UUID,
	run *resourcev1.RunSettings,
	revision int64,
) error {
	t.Helper()
	deployments := NewDeploymentServer(f.pool, f.queries,
		&fakeResolver{digest: testDigest, entrypoint: testEntrypoint, cmd: testCmd}, testRegistryHost,
		testServiceDefaults(), testClusterSilentAfter, testMaxPlacementBytes, limits.Defaults(), nil)
	server := NewResourceServer(f.pool, f.queries, testServiceDefaults(), testClusterSilentAfter,
		limits.Defaults(), nil, nil, nil, deployments)
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		ActorType: genDb.DeploymentActorTypeUser, Method: genDb.DeploymentMethodWeb,
		Scopes: append(f.workspaceReadScopes(t),
			genDb.EntityScope{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeWrite}),
	})
	_, err := server.UpdateResource(ctx, &resourcev1.UpdateResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: environmentID.String(), Run: run, RunRevision: revision,
	})
	return err
}

const (
	resourceDeploymentsQuery = `SELECT count(*) FROM deployments WHERE resource_id = $1`
	serverCommand            = "/bin/server"
)

func imageRun(env map[string]string) *resourcev1.RunSettings {
	return &resourcev1.RunSettings{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
		Env:   env,
	}
}

func TestSavingRunSettingsWhereNothingRunsOnlySavesThem(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	env := map[string]string{buildModeKey: releaseMode}
	if err := saveRun(t, f, f.envID, imageRun(env)); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, resourceDeploymentsQuery); n != 0 {
		t.Fatalf("%d deployments after the save, want none", n)
	}
	wantRun(t, storedRunOf(t, f, f.resourceID, f.envID), env, nil)
	got, err := getResourceEnv(t, f, f.resourceID, f.envID)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got.GetEnv(), env) {
		t.Fatalf("GetResourceEnv = %v, want %v", got.GetEnv(), env)
	}
}

func TestSavingRunSettingsRollsOutWhereTheServiceRuns(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	deployEnv(t, f, rolledBackValue)
	f.finishRollouts(t)
	before := f.count(t, resourceDeploymentsQuery)

	env := map[string]string{buildModeKey: deployedValue}
	run := imageRun(env)
	run.Command = []string{serverCommand}
	if err := saveRun(t, f, f.envID, run); err != nil {
		t.Fatal(err)
	}
	if after := f.count(t, resourceDeploymentsQuery); after != before+1 {
		t.Fatalf("deployments %d -> %d, want one rollout", before, after)
	}
	deployed := desiredPayload(t, f).AppSpec.ServiceSpec.Deployment
	if !maps.Equal(deployed.Env, env) || len(deployed.Command) != 1 || deployed.Command[0] != serverCommand {
		t.Fatalf("placed env %v and command %v, want the saved %v and /bin/server", deployed.Env, deployed.Command, env)
	}
	wantRun(t, storedRunOf(t, f, f.resourceID, f.envID), env, []string{serverCommand})
}

func TestDeployWithoutASpecRunsTheStoredSettings(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	env := map[string]string{buildModeKey: releaseMode}
	if err := saveRun(t, f, f.envID, imageRun(env)); err != nil {
		t.Fatal(err)
	}

	if _, err := deployRequest(t, f, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
	}); err != nil {
		t.Fatal(err)
	}
	deployed := desiredPayload(t, f).AppSpec.ServiceSpec.Deployment
	if !maps.Equal(deployed.Env, env) || !strings.HasSuffix(deployed.Image, testDigest) {
		t.Fatalf("placed env %v and image %s, want the stored %v pinned by digest", deployed.Env, deployed.Image, env)
	}
}

func TestDeployWithoutASpecNeedsAStoredImage(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	_, err := deployRequest(t, f, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
	})
	wantCode(t, err, connect.CodeFailedPrecondition)
}

func TestSavingRunSettingsChecksTheRunRevision(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	loaded := testResourceConfiguration(t, f.queries, f.resourceID, f.envID).RunRevision
	if err := saveRun(t, f, f.envID, imageRun(map[string]string{buildModeKey: deployedValue})); err != nil {
		t.Fatal(err)
	}
	err := saveRunAt(t, f, f.envID, imageRun(map[string]string{buildModeKey: rolledBackValue}), loaded)
	wantCode(t, err, connect.CodeFailedPrecondition)
	wantRun(t, storedRunOf(t, f, f.resourceID, f.envID), map[string]string{buildModeKey: deployedValue}, nil)
}

func TestSavingRunSettingsResolvesSecretsInTheirEnvironment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	staging := f.addStagingEnvironment(t)
	if _, err := f.pool.Exec(t.Context(), `INSERT INTO resource_environments
(resource_id, environment_id, workspace_id, spec, spec_version) VALUES ($1, $2, $3, $4, 1)`,
		f.resourceID, staging, f.workspaceID(t), []byte(sameRegionSpec)); err != nil {
		t.Fatal(err)
	}
	f.storeSecret(t, newTestKeyProvider(t, "k1"), databaseURLName, stripeValue)
	run := imageRun(secretEnvOf([]string{databaseURLName}))

	wantCode(t, saveRun(t, f, staging, run), connect.CodeFailedPrecondition)
	if err := saveRun(t, f, f.envID, run); err != nil {
		t.Fatalf("save in the environment that has the secret: %v", err)
	}
	stored := string(testResourceConfiguration(t, f.queries, f.resourceID, f.envID).Spec)
	if strings.Contains(stored, stripeValue) {
		t.Fatalf("stored spec %s carries the secret value", stored)
	}
}

func TestSavingRunSettingsRefusesInvalidVariableNames(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	wantCode(t, saveRun(t, f, f.envID, imageRun(map[string]string{"1BAD": "x"})), connect.CodeInvalidArgument)
}

func TestSavingRunSettingsOfAResourceLocoYamlManagesIsRefused(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	applyOK(t, f, planFileHeader+applyFileWorker, applyOptions{})
	worker, _ := f.resourceByName(t, applyWorker)
	f.resourceID = worker.ID
	err := saveRun(t, f, f.envID, imageRun(map[string]string{workerLogLevelKey: editedLogLevel}))
	wantCode(t, err, errPartialRegionEdit.Code())
}

func TestPushDeployRunsTheStoredVariables(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	saved := proto.CloneOf(storedRunOf(t, f.deployFixture, f.resourceID, f.envID))
	saved.Env = map[string]string{buildModeKey: deployedValue}
	if err := recordRunSettings(t.Context(), f.queries, f.resourceID, f.envID, saved); err != nil {
		t.Fatal(err)
	}
	f.push(t, pushPayload("refs/heads/main"))
	f.work(t)
	deployments := f.pushDeployments(t)
	if len(deployments) != 1 {
		t.Fatalf("push deployments = %d, want 1", len(deployments))
	}
	spec, err := converter.StoredDeploymentSpec(deployments[0], genDb.ResourceTypeService)
	if err != nil {
		t.Fatal(err)
	}
	if got := spec.GetService().GetEnv(); !maps.Equal(got, saved.GetEnv()) {
		t.Fatalf("push deployed env %v, want the stored %v", got, saved.GetEnv())
	}
}

func TestPlanComparesTheFileWithTheStoredVariables(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	applyOK(t, f, planFileHeader+applyFileWorker, applyOptions{})
	worker, _ := f.resourceByName(t, applyWorker)
	saved := proto.CloneOf(storedRunOf(t, f, worker.ID, f.envID))
	saved.Env = map[string]string{workerLogLevelKey: editedLogLevel}
	if err := recordRunSettings(t.Context(), f.queries, worker.ID, f.envID, saved); err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(applyFileWorker, "LOG_LEVEL: info", "LOG_LEVEL: "+editedLogLevel, 1)
	wantCleanPlan(t, f, planFileHeader+edited)
}

func TestDeletingAPreviewDeletesItsStoredSettings(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.markClustersHealthy(t)
	preview := f.addPreview(t, f.envID, "pr-9", time.Now().Add(time.Hour))
	if _, err := deployServiceIn(t, f, imageService(), preview); err != nil {
		t.Fatal(err)
	}
	stored := `SELECT count(*) FROM resource_environments WHERE environment_id = $1 AND run <> '{}'::jsonb`
	if n := countRows(t, f.pool, stored, preview); n != 1 {
		t.Fatalf("%d stored run settings in the preview, want 1", n)
	}
	server := NewEnvironmentServer(f.pool, f.queries, nil, limits.Defaults(), nil)
	if _, err := server.DeleteEnvironment(f.tenant.owner(t), &environmentv1.DeleteEnvironmentRequest{
		EnvironmentId: preview.String(),
	}); err != nil {
		t.Fatal(err)
	}
	if n := countRows(
		t,
		f.pool,
		`SELECT count(*) FROM resource_environments WHERE environment_id = $1`,
		preview,
	); n != 0 {
		t.Fatalf("%d settings rows of the deleted preview remain", n)
	}
}

func TestACopiedEnvironmentDeploysTheCopiedVariablesAndSecrets(t *testing.T) {
	t.Parallel()
	f := newCopyFixture(t)
	if err := f.add(t, f.tenant.owner(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.staging.String(),
	}, f.workspaceScope(genDb.ScopeRead)); err != nil {
		t.Fatalf("deploy staging from its stored settings: %v", err)
	}

	var desired []byte
	var secretEnv map[string]string
	if err := f.pool.QueryRow(t.Context(), `SELECT desired_spec, secret_env FROM placements
WHERE resource_id = $1 AND environment_id = $2 AND NOT desired_deleted`, f.resourceID, f.staging).
		Scan(&desired, &secretEnv); err != nil {
		t.Fatal(err)
	}
	var payload locoControllerV1.PlacementPayload
	if err := json.Unmarshal(desired, &payload); err != nil {
		t.Fatal(err)
	}
	if got := payload.AppSpec.ServiceSpec.Deployment.Env["PLAIN"]; got != "plain" {
		t.Fatalf("staging runs PLAIN=%q, want the copied plain", got)
	}
	if want := secretEnvOf([]string{databaseURLName, copyKeptSecret}); !maps.Equal(secretEnv, want) {
		t.Fatalf("staging placement reads secrets %v, want %v", secretEnv, want)
	}
	if got := f.secrets(t, f.staging); got[databaseURLName] != copyDatabaseURL {
		t.Fatalf("staging secrets = %v, want the copied %s", got, databaseURLName)
	}
}

func TestReapplyingAFileAfterACanceledDeployRunsTheFileAgain(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	f.addOtherRegionCluster(t)
	withMode := func(mode string) string {
		return planFileHeader + strings.Replace(applyFileTwoRegions, "    port: 8080\n",
			"    port: 8080\n    env: { MODE: "+mode+" }\n", 1)
	}
	applyOK(t, f, withMode("A"), applyOptions{})
	f.finishRollouts(t)
	worker, _ := f.resourceByName(t, applyWorker)
	b := applyOK(t, f, withMode("B"), applyOptions{}).GetDeployments()[0].GetDeploymentId()
	f.reportReady(t, f.placementOf(t, worker.ID, f.clusterID))
	if rollbacks := f.cancelWithRollback(t, b); len(rollbacks) != 1 {
		t.Fatalf("rollbacks = %v, want one", rollbacks)
	}
	if got := storedRunOf(t, f, worker.ID, f.envID).GetEnv()["MODE"]; got != "B" {
		t.Fatalf("stored MODE after the cancel = %q, want the canceled request's B", got)
	}

	resp := applyOK(t, f, withMode("A"), applyOptions{})
	if len(resp.GetDeployments()) != 1 {
		t.Fatalf("reapplying A = %v, want one deployment", resp)
	}
	got, err := getResourceEnv(t, f, worker.ID, f.envID)
	if err != nil {
		t.Fatal(err)
	}
	if got.GetEnv()["MODE"] != "A" {
		t.Fatalf("GetResourceEnv after reapplying = %v, want MODE A", got.GetEnv())
	}
	deployed, err := f.queries.GetDeploymentByID(
		t.Context(),
		uuid.MustParse(resp.GetDeployments()[0].GetDeploymentId()),
	)
	if err != nil {
		t.Fatal(err)
	}
	if deployed.PlainEnv["MODE"] != "A" {
		t.Fatalf("the reapply deployed MODE=%q, want A", deployed.PlainEnv["MODE"])
	}
}
