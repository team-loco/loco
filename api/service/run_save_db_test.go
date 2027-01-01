package service

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/varref"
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
	return saveRunAs(t, f, environmentID, run, revision, f.workspaceReadScopes(t)...)
}

// saveRunAs is saveRunAt for a caller with write on the fixture's resource and the extra scopes.
func saveRunAs(
	t *testing.T,
	f *deployFixture,
	environmentID uuid.UUID,
	run *resourcev1.RunSettings,
	revision int64,
	extra ...genDb.EntityScope,
) error {
	t.Helper()
	return updateAs(t, f, &resourcev1.UpdateResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: environmentID.String(), Run: run, RunRevision: revision,
	}, extra...)
}

// updateAs updates the fixture's resource with write access to it and the extra scopes.
func updateAs(
	t *testing.T, f *deployFixture, req *resourcev1.UpdateResourceRequest, extra ...genDb.EntityScope,
) error {
	t.Helper()
	resolver := &fakeResolver{digest: testDigest, entrypoint: testEntrypoint, cmd: testCmd}
	return updateResolving(t, f, resolver, req, extra...)
}

// updateResolving is updateAs with the registry answering through resolver.
func updateResolving(
	t *testing.T, f *deployFixture, resolver ImageResolver, req *resourcev1.UpdateResourceRequest,
	extra ...genDb.EntityScope,
) error {
	t.Helper()
	_, err := saveResolving(t, f, resolver, req, extra...)
	return err
}

func saveResolving(
	t *testing.T, f *deployFixture, resolver ImageResolver, req *resourcev1.UpdateResourceRequest,
	extra ...genDb.EntityScope,
) (*resourcev1.UpdateResourceResponse, error) {
	t.Helper()
	deployments := NewDeploymentServer(f.pool, f.queries, resolver, testRegistryHost,
		testServiceDefaults(), testClusterSilentAfter, testMaxPlacementBytes, limits.Defaults(), nil)
	server := NewResourceServer(f.pool, f.queries, testServiceDefaults(), testClusterSilentAfter,
		limits.Defaults(), nil, nil, nil, deployments)
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		ActorType: genDb.DeploymentActorTypeUser, Method: genDb.DeploymentMethodWeb,
		Scopes: append(extra,
			genDb.EntityScope{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeWrite}),
	})
	return server.UpdateResource(ctx, req)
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
	run := imageRun(env)
	run.Args = []string{"npm run worker"}
	if err := saveRun(t, f, f.envID, run); err != nil {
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
	if !slices.Equal(deployed.Args, run.GetArgs()) {
		t.Fatalf("placed args %v, want the stored %v", deployed.Args, run.GetArgs())
	}
}

func TestDeployWithoutASpecNeedsAStoredImage(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	_, err := deployRequest(t, f, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
	})
	if !errors.Is(err, errNothingToDeploy) {
		t.Fatalf("deploy without a spec or a stored image: %v, want %v", err, errNothingToDeploy)
	}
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
	stored := string(testResourceConfiguration(t, f.queries, f.resourceID, f.envID).Run)
	if strings.Contains(stored, stripeValue) || !strings.Contains(stored, "secrets."+databaseURLName) {
		t.Fatalf("stored run settings %s, want the secret reference and never its value", stored)
	}
}

func TestSavingRunSettingsRequiresReadOnTheReferencedResource(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	f.referencedResource(t, nil, plainResolution(map[string]string{}))
	save := func(value string) error {
		revision := testResourceConfiguration(t, f.queries, f.resourceID, f.envID).RunRevision
		return saveRunAs(t, f, f.envID, imageRun(map[string]string{apiURLName: value}), revision)
	}
	if err := save("plain"); err != nil {
		t.Fatalf("save without a reference: %v", err)
	}
	for _, key := range []string{varref.PrivateURL, missingName} {
		wantCode(t, save(ref(referencedService, key)), connect.CodePermissionDenied)
	}
}

func TestSavingRunSettingsRefusesInvalidVariableNames(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	wantCode(t, saveRun(t, f, f.envID, imageRun(map[string]string{"1BAD": "x"})), connect.CodeInvalidArgument)
}

func TestSavingRunSettingsRefusesVariablesOverASizeLimit(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	saved := map[string]string{buildModeKey: releaseMode}
	if err := saveRun(t, f, f.envID, imageRun(saved)); err != nil {
		t.Fatal(err)
	}
	full := strings.Repeat("v", varref.MaxValueBytes)
	for want, env := range map[error]map[string]string{
		varref.ErrValueTooLarge: {"A": full + "v"},
		varref.ErrTotalTooLarge: {"A": full, "B": full, "C": full, "D": full},
	} {
		if err := saveRun(t, f, f.envID, imageRun(env)); !errors.Is(err, want) {
			t.Errorf("save = %v, want %v", err, want)
		}
	}
	wantRun(t, storedRunOf(t, f, f.resourceID, f.envID), saved, nil)
}

func TestRedeployRunsTheRecordedVariablesOverASizeLimit(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	created, err := deployService(t, f, imageService())
	if err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	recorded := map[string]string{"A": strings.Repeat("v", varref.MaxTotalBytes+1)}
	if _, err = f.pool.Exec(t.Context(), `UPDATE deployment_requests
		SET plain_env = $2, spec = jsonb_set(spec, '{env}', $2::jsonb)
		WHERE resource_id = $1`,
		f.resourceID, recorded); err != nil {
		t.Fatal(err)
	}
	if _, err = deployRequest(t, f, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Regions: []string{testRegion},
		Trigger:            deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_REDEPLOY,
		SourceDeploymentId: created.GetDeploymentId(),
	}); err != nil {
		t.Fatalf("redeploy: %v", err)
	}
	if got := desiredPayload(t, f).AppSpec.ServiceSpec.Deployment.Env; !maps.Equal(got, recorded) {
		t.Fatalf("placed %d variables with A of %d bytes, want the recorded ones", len(got), len(got["A"]))
	}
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

func TestPlanComparesTheFileWithTheStoredAndTheRunningVariables(t *testing.T) {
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
	for _, file := range []string{applyFileWorker, edited} {
		resp, err := plan(t, f, planFileHeader+file, f.workspaceReadScopes(t))
		if err != nil {
			t.Fatal(err)
		}
		ops := resp.GetOperations()
		if len(ops) != 1 || len(ops[0].GetChanges()) != 1 ||
			ops[0].GetChanges()[0].GetPath() != "env."+workerLogLevelKey {
			t.Fatalf("plan of %q = %v, want one update of %s: the file differs from the stored or the running value",
				file, ops, workerLogLevelKey)
		}
	}
}

func TestDeletingAPreviewDeletesTheRunSettingsSavedThere(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.markClustersHealthy(t)
	preview := f.addPreview(t, f.envID, "pr-9", time.Now().Add(time.Hour))
	if _, err := f.pool.Exec(t.Context(), `INSERT INTO resource_environments
(resource_id, environment_id, workspace_id, spec, spec_version) VALUES ($1, $2, $3, $4, 1)`,
		f.resourceID, preview, f.workspaceID(t), []byte(sameRegionSpec)); err != nil {
		t.Fatal(err)
	}
	if err := saveRun(t, f, preview, imageRun(map[string]string{buildModeKey: releaseMode})); err != nil {
		t.Fatalf("save run settings in the preview: %v", err)
	}
	server := NewEnvironmentServer(f.pool, f.queries, nil, limits.Defaults(), nil)
	if _, err := server.DeleteEnvironment(f.tenant.owner(t), &environmentv1.DeleteEnvironmentRequest{
		EnvironmentId: preview.String(),
	}); err != nil {
		t.Fatal(err)
	}
	remaining := `SELECT count(*) FROM resource_environments WHERE environment_id = $1`
	if n := countRows(t, f.pool, remaining, preview); n != 0 {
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

func TestDeployWithoutASpecOfAPrivateServiceCarriesNoPort(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(
		t,
		f,
		`{"regions":{"us-ca-1":{"enabled":true,"cpu":"100m","memory":"128Mi","minReplicas":1,"maxReplicas":1}}}`,
	)
	if err := saveRun(t, f, f.envID, imageRun(map[string]string{buildModeKey: releaseMode})); err != nil {
		t.Fatal(err)
	}
	if _, err := deployRequest(t, f, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
	}); err != nil {
		t.Fatalf("deploy a private service without a spec: %v", err)
	}
	if port := desiredPayload(t, f).AppSpec.ServiceSpec.Deployment.Port; port != nil {
		t.Fatalf("placed port %d, want none", *port)
	}
}

func TestJobRunSettingsSaveAndDeployWithoutASpec(t *testing.T) {
	t.Parallel()
	f := newJobFixture(t, testJobSchedule)
	f.deployJob(t, &deploymentv1.JobDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
		Env:   map[string]string{buildModeKey: rolledBackValue},
	})
	saved := imageRun(map[string]string{buildModeKey: deployedValue})
	if err := saveRun(t, f.deployFixture, f.envID, saved); err != nil {
		t.Fatalf("save a deployed job's run settings: %v", err)
	}
	if got := f.jobSpec(t).Container.Env[buildModeKey]; got != deployedValue {
		t.Fatalf("the job runs %s=%q after the save, want %q", buildModeKey, got, deployedValue)
	}
	before := f.count(t, resourceDeploymentsQuery)
	if _, err := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
	}, f.workspaceScopes...); err != nil {
		t.Fatalf("deploy the job without a spec: %v", err)
	}
	if after := f.count(t, resourceDeploymentsQuery); after != before+1 {
		t.Fatalf("deployments %d -> %d, want one", before, after)
	}
	if got := f.jobSpec(t).Container.Env[buildModeKey]; got != deployedValue {
		t.Fatalf("the job's deploy runs %s=%q, want the stored %q", buildModeKey, got, deployedValue)
	}
}

func TestReapplyingTheCanceledFileRunsItAgain(t *testing.T) {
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

	resp := applyOK(t, f, withMode("B"), applyOptions{})
	if len(resp.GetDeployments()) != 1 {
		t.Fatalf("reapplying the canceled B = %v, want one deployment over the A that runs", resp)
	}
	deployed, err := f.queries.GetDeploymentByID(
		t.Context(),
		uuid.MustParse(resp.GetDeployments()[0].GetDeploymentId()),
	)
	if err != nil {
		t.Fatal(err)
	}
	if deployed.PlainEnv["MODE"] != "B" {
		t.Fatalf("the reapply deployed MODE=%q, want B", deployed.PlainEnv["MODE"])
	}
}

func TestSavingUnchangedRunSettingsDeploysNothing(t *testing.T) {
	t.Parallel()
	const dropVolumes = "UPDATE resource_environments SET run = run #- '{build,volumes}' WHERE resource_id = $1"
	for name, recorded := range map[string]bool{
		"stored with the image's volumes": true, "stored without the image's volumes": false,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newDeployFixture(t)
			seedDeployment(t, f, sameRegionSpec)
			deployEnv(t, f, deployedValue)
			f.finishRollouts(t)
			if !recorded {
				if _, err := f.pool.Exec(t.Context(), dropVolumes, f.resourceID); err != nil {
					t.Fatal(err)
				}
			}
			before, revision := f.count(t, resourceDeploymentsQuery), runRevision(t, f)
			if err := saveRun(t, f, f.envID, imageRun(map[string]string{buildModeKey: deployedValue})); err != nil {
				t.Fatal(err)
			}
			if after := f.count(t, resourceDeploymentsQuery); after != before {
				t.Errorf("deployments %d -> %d after saving what is stored, want none", before, after)
			}
			if after := runRevision(t, f); after != revision {
				t.Errorf("run revision %d -> %d, want unchanged", revision, after)
			}
		})
	}
}

func TestRunSettingsSaveAloneWithoutRegionsOrJob(t *testing.T) {
	t.Parallel()
	run := &resourcev1.RunSettings{Env: map[string]string{buildModeKey: releaseMode}}
	for _, req := range []*resourcev1.UpdateResourceRequest{
		{ResourceId: uuid.NewString(), EnvironmentId: uuid.NewString(), Run: run, Regions: &resourcev1.RegionTargets{}},
		{ResourceId: uuid.NewString(), EnvironmentId: uuid.NewString(), Run: run, Job: &resourcev1.JobSpec{}},
	} {
		if err := protovalidate.Validate(req); err == nil || !strings.Contains(err.Error(), "run is saved on its own") {
			t.Fatalf("validate %v = %v, want the run-alone rule", req, err)
		}
	}
	alone := &resourcev1.UpdateResourceRequest{ResourceId: uuid.NewString(), EnvironmentId: uuid.NewString(), Run: run}
	if err := protovalidate.Validate(alone); err != nil {
		t.Fatalf("validate a run save alone: %v", err)
	}
}

// holdRunSave saves run settings in a transaction that holds the environment's lock, as a save
// does. The function it returns waits until another transaction waits for that lock, then commits.
func holdRunSave(t *testing.T, f *deployFixture, run *resourcev1.RunSettings) func() {
	t.Helper()
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	qtx := genDb.New(tx)
	if _, err = lockEnvironment(t.Context(), qtx, f.envID); err != nil {
		t.Fatal(err)
	}
	if err = recordRunSettings(t.Context(), qtx, f.resourceID, f.envID, run); err != nil {
		t.Fatal(err)
	}
	return func() {
		dbtest.WaitForLockWaiters(t, f.pool, 1)
		if commitErr := tx.Commit(context.Background()); commitErr != nil {
			t.Error(commitErr)
		}
	}
}

func TestDeployWithoutASpecRacingASaveIsRefused(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	if err := saveRun(t, f, f.envID, imageRun(map[string]string{buildModeKey: rolledBackValue})); err != nil {
		t.Fatal(err)
	}
	saved := storedRunOf(t, f, f.resourceID, f.envID)
	saved.Env = map[string]string{buildModeKey: deployedValue}
	commit := holdRunSave(t, f, saved)
	done := make(chan error, 1)
	go func() {
		_, err := deployRequest(t, f, &deploymentv1.CreateDeploymentRequest{
			ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
		})
		done <- err
	}()
	commit()
	if err := <-done; !errors.Is(err, errRunRevisionMoved) {
		t.Fatalf("deploy that read the settings before a save committed: %v, want %v", err, errRunRevisionMoved)
	}
}

func TestPushDeployRacingASaveRunsTheSavedVariables(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	f.push(t, pushPayload("refs/heads/main"))
	jobs := f.queuedJobs(t)
	if len(jobs) != 1 {
		t.Fatalf("queued pushes = %d, want 1", len(jobs))
	}
	saved := proto.CloneOf(storedRunOf(t, f.deployFixture, f.resourceID, f.envID))
	saved.Env = map[string]string{buildModeKey: deployedValue}
	commit := holdRunSave(t, f.deployFixture, saved)
	done := make(chan error, 1)
	go func() { done <- f.run(t, jobs[0]) }()
	commit()
	if err := <-done; err != nil {
		t.Fatalf("push: %v", err)
	}
	deployments := f.pushDeployments(t)
	if len(deployments) != 1 {
		t.Fatalf("push deployments = %d, want 1", len(deployments))
	}
	spec, err := converter.StoredDeploymentSpec(deployments[0], genDb.ResourceTypeService)
	if err != nil {
		t.Fatal(err)
	}
	if got := spec.GetService().GetEnv(); !maps.Equal(got, saved.GetEnv()) {
		t.Fatalf("push deployed env %v, want the save it waited for, %v", got, saved.GetEnv())
	}
}

func TestApplyRollsOutTheRegionThatRunsOtherVariables(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	f.addOtherRegionCluster(t)
	withMode := func(mode string) string {
		return planFileHeader + strings.Replace(applyFileTwoRegions, "    port: 8080\n",
			"    port: 8080\n    env: { MODE: "+mode+" }\n", 1)
	}
	const oldMode, newMode = "previous", "current"
	applyOK(t, f, withMode(oldMode), applyOptions{})
	f.finishRollouts(t)
	worker, _ := f.resourceByName(t, applyWorker)
	service := imageService()
	service.Env = map[string]string{"MODE": newMode}
	f.resourceID = worker.ID
	if _, err := deployService(t, f, service); err != nil {
		t.Fatalf("deploy MODE=new to %s only: %v", testRegion, err)
	}

	resp := applyOK(t, f, withMode(newMode), applyOptions{})
	if len(resp.GetDeployments()) != 1 || !slices.Contains(resp.GetDeployments()[0].GetRegions(), otherRegion) {
		t.Fatalf("apply of MODE=new = %v, want a rollout to %s, which still runs MODE=old", resp, otherRegion)
	}
}

func TestARegionRolloutRunsTheRunningBuildOverAStoredImage(t *testing.T) {
	t.Parallel()
	f := prepareRegionSave(t, false)
	build := f.addSucceededBuild(t, "svc", testDockerfile, ".")
	if _, err := deployService(t, f, &deploymentv1.ServiceDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: new(build.String())},
		Port:  new(int32(8080)),
	}); err != nil {
		t.Fatalf("deploy the build: %v", err)
	}
	f.finishRollouts(t)
	canceled, err := deployService(t, f, imageService())
	if err != nil {
		t.Fatal(err)
	}
	if err = f.cancelDeployment(t, canceled.GetDeploymentId()); err != nil {
		t.Fatal(err)
	}
	if got := storedRunOf(t, f, f.resourceID, f.envID).GetBuild().GetType(); got != buildSourceTypeImage {
		t.Fatalf("stored build type = %q, want the canceled image", got)
	}

	targets, revision := regionTargets(t, f)
	targets[otherRegion] = proto.CloneOf(targets[testRegion])
	if err = updateResourceRegions(t, f, targets, revision); err != nil {
		t.Fatal(err)
	}
	var buildID *uuid.UUID
	if err = f.pool.QueryRow(t.Context(), `SELECT d.build_id FROM deployment_requests d
JOIN placements p ON p.deployment_id = d.id WHERE p.resource_id = $1 AND p.region = $2`,
		f.resourceID, otherRegion).Scan(&buildID); err != nil {
		t.Fatal(err)
	}
	if buildID == nil || *buildID != build {
		t.Fatalf("%s runs build %v, want the running build %s", otherRegion, buildID, build)
	}
}

func TestJobRunSettingsSaveKeepsTheStoredSchedule(t *testing.T) {
	t.Parallel()
	f := newJobFixture(t, testJobSchedule)
	f.deployJob(t, &deploymentv1.JobDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
	})
	settings, _ := f.settings(t)
	settings.Schedule = testNightlySchedule
	if err := saveJobSettings(t.Context(), f.queries, f.resourceID, f.envID, settings, nil); err != nil {
		t.Fatal(err)
	}
	if err := saveRun(t, f.deployFixture, f.envID, imageRun(map[string]string{buildModeKey: releaseMode})); err != nil {
		t.Fatal(err)
	}
	if got := f.jobSpec(t).Schedule; got != testNightlySchedule {
		t.Fatalf("the save's version runs schedule %q, want the stored %q", got, testNightlySchedule)
	}
}
