package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/reqctx"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

const (
	planPartial      = "web"
	planOtherPartial = "backend"
	planNew          = "new"
	planOld          = "old"
	planSvc          = "svc"
	planOwned        = "owned"
	planTheirs       = "theirs"
	testBuildContext = "services/web"
	// railpackBuild is the Dockerfile path of a build made with Railpack.
	railpackBuild  = ""
	planRoutedSpec = `{"routing":{"port":8080,"pathPrefix":"/","idleTimeout":45},` +
		`"regions":{"us-ca-1":{"enabled":true,"cpu":"100m",` +
		`"memory":"64Mi","minReplicas":1,"maxReplicas":1}}}`
	planFileHeader = "version: 1\npartial: web\nservices:\n"
	planFileSvc    = `  svc:
    port: 8080
    routing: {}
    regions:
      us-ca-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }
`
	planFileOwned = `  owned:
    port: 8080
    routing: {}
    regions:
      us-ca-1: { cpu: 250m, memory: 64Mi, replicas: { min: 1, max: 1 } }
`
	planFileNew = `  new:
    port: 8080
    routing: {}
    regions:
      us-ca-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }
`
	planFileTheirs = `  theirs:
    port: 8080
    routing: {}
    regions:
      us-ca-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }
`
)

func (f *deployFixture) setRoutedSpec(t *testing.T) {
	t.Helper()
	update := `UPDATE resource_environments SET spec = $2 WHERE resource_id = $1 AND environment_id = $3`
	if _, err := f.pool.Exec(context.Background(), update, f.resourceID, planRoutedSpec, f.envID); err != nil {
		t.Fatalf("set spec: %v", err)
	}
}

// addResource creates a service with planRoutedSpec owned by partial.
func (f *deployFixture) addResource(t *testing.T, name, partial string) {
	t.Helper()
	spec := &resourcev1.ServiceSpec{}
	if err := protojson.Unmarshal([]byte(planRoutedSpec), spec); err != nil {
		t.Fatalf("decode %s spec: %v", name, err)
	}
	id := f.tenant.resource(t, f.workspaceID(t), name, spec)
	server := NewResourceServer(
		f.pool,
		f.queries,
		testServiceDefaults(),
		testClusterSilentAfter,
		limits.Defaults(),
		nil,
		nil,
		nil,
		nil,
	)
	request := &resourcev1.TransferPartialRequest{ResourceId: id.String(), Partial: partial}
	if _, err := server.TransferPartial(f.tenant.owner(t), request); err != nil {
		t.Fatalf("give %s to partial %s: %v", name, partial, err)
	}
}

func planFileOwnedAsLive() string {
	return strings.Replace(planFileOwned, "250m", "100m", 1)
}

func newPlanServer(f *deployFixture) *PlanServer {
	resolver := &fakeResolver{digest: testDigest}
	return NewPlanServer(
		f.pool,
		f.queries,
		resolver,
		testRegistryHost,
		testServiceDefaults(),
		testSecretConfig(),
		testClusterSilentAfter,
		limits.Defaults(),
		mustPurgeQueue(f.pool),
		nil,
		BuildConfig{},
		nil,
		NewStoragePlacer(
			f.queries,
			testServiceDefaults(),
			testClusterSilentAfter,
			limits.Defaults(),
			BucketConfig{Provider: testKeys("k1")},
		),
	)
}

func plan(t *testing.T, f *deployFixture, file string, scopes []genDb.EntityScope) (*planv1.PlanResponse, error) {
	t.Helper()
	return planIn(t, f, f.envID, file, scopes)
}

func planIn(
	t *testing.T,
	f *deployFixture,
	environmentID uuid.UUID,
	file string,
	scopes []genDb.EntityScope,
) (*planv1.PlanResponse, error) {
	t.Helper()
	server := newPlanServer(f)
	ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{Scopes: scopes})
	req := &planv1.PlanRequest{File: []byte(file), EnvironmentId: environmentID.String()}
	resp, err := server.Plan(ctx, req)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (f *deployFixture) workspaceReadScopes(t *testing.T) []genDb.EntityScope {
	t.Helper()
	return []genDb.EntityScope{
		{EntityType: genDb.EntityTypeWorkspace, EntityID: f.workspaceID(t), Scope: genDb.ScopeRead},
	}
}

func (f *deployFixture) markClustersHealthy(t *testing.T) {
	t.Helper()
	setHeartbeats(t, f.pool, time.Now(), clusterHealthHealthy)
}

func seedPlanWorkspace(t *testing.T, f *deployFixture) {
	t.Helper()
	f.markClustersHealthy(t)
	f.setRoutedSpec(t)
	f.addResource(t, planOld, planPartial)
	f.addResource(t, planTheirs, planOtherPartial)
	f.addSucceededBuild(t, planOld, railpackBuild, defaultBuildContext)
	f.addSucceededBuild(t, planTheirs, railpackBuild, defaultBuildContext)
	svcBuild := f.addSucceededBuild(t, planSvc, railpackBuild, defaultBuildContext)
	f.runBuild(t, planSvc, svcBuild)
	f.addRunningOwned(t)
}

func TestPlanReportsCreateUpdateImportAndDelete(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedPlanWorkspace(t, f)
	file := planFileHeader + planFileNew + planFileSvc + planFileOwned

	resp, err := plan(t, f, file, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(resp.GetErrors()) != 0 {
		t.Fatalf("errors = %v, want none", resp.GetErrors())
	}
	if want := f.revision(t, f.envID); resp.GetRevision() != want {
		t.Fatalf("revision = %d, want %d", resp.GetRevision(), want)
	}

	kinds := map[string]planv1.PlanOperationKind{}
	for _, op := range resp.GetOperations() {
		kinds[op.GetService()] = op.GetKind()
	}
	want := map[string]planv1.PlanOperationKind{
		planNew:   planv1.PlanOperationKind_PLAN_OPERATION_KIND_CREATE,
		planOld:   planv1.PlanOperationKind_PLAN_OPERATION_KIND_DELETE,
		planOwned: planv1.PlanOperationKind_PLAN_OPERATION_KIND_UPDATE,
		planSvc:   planv1.PlanOperationKind_PLAN_OPERATION_KIND_IMPORT,
	}
	if len(kinds) != len(want) {
		t.Fatalf("operations = %v, want %v", resp.GetOperations(), want)
	}
	for service, kind := range want {
		if kinds[service] != kind {
			t.Errorf("%s = %v, want %v", service, kinds[service], kind)
		}
	}

	for _, op := range resp.GetOperations() {
		switch op.GetService() {
		case planNew:
			if !op.GetNeedsDeploy() || op.GetDestructive() {
				t.Errorf("new = %v, want needs_deploy without destructive", op)
			}
		case planOld:
			if !op.GetDestructive() {
				t.Errorf("old = %v, want destructive", op)
			}
		case planOwned:
			changes := op.GetChanges()
			if len(changes) != 1 || changes[0].GetPath() != "regions.us-ca-1.cpu" ||
				changes[0].GetBefore() != "100m" || changes[0].GetAfter() != "250m" {
				t.Errorf("owned changes = %v, want only the cpu change", changes)
			}
		case planSvc:
			if len(op.GetChanges()) != 0 {
				t.Errorf("svc changes = %v, want none", op.GetChanges())
			}
		}
	}
}

func (f *deployFixture) addSucceededBuild(t *testing.T, resourceName, dockerfile, buildContext string) uuid.UUID {
	t.Helper()
	insert := `
INSERT INTO builds (platform, resource_id, status, source_type, source_key, source_size, dockerfile_path,
                    context,
                    image_repository, image_digest, requested_by_audit_id, finished_at, origin_environment_id)
SELECT 'linux/amd64', r.id, 'succeeded', 'upload', 'src/' || gen_random_uuid(), 1, NULLIF($3, ''), $4,
       'registry.loco.test/' || r.slug,
       $2, $5, NOW(), $6
FROM resources r WHERE r.slug = $1
RETURNING id`
	args := []any{resourceName, testDigest, dockerfile, buildContext, f.requestedBy, f.envID}
	var id uuid.UUID
	if err := f.pool.QueryRow(context.Background(), insert, args...).Scan(&id); err != nil {
		t.Fatalf("add build for %s: %v", resourceName, err)
	}
	return id
}

func (f *deployFixture) runBuild(t *testing.T, resourceName string, buildID uuid.UUID) {
	t.Helper()
	spec := fmt.Sprintf(`{"build":{"type":"dockerfile","image":"%s/%s@%s","buildId":"%s"},"port":8080,`+
		`"regions":{"%s":{"cpu":"100m","memory":"64Mi","minReplicas":1,"maxReplicas":1}}}`,
		testRegistryHost, resourceName, testDigest, buildID, testRegion)
	insert := `
WITH d AS (
    INSERT INTO deployment_requests (requested_by_audit_id, resource_id, trigger, spec, spec_version,
    environment_id, started_at, build_id, image_repository, image_digest) SELECT $6, id, 'deploy', $4, 1, $5,
    NOW(), $7, $8, $9 FROM resources WHERE name = $1
    RETURNING id, resource_id
), dp AS (
    INSERT INTO deployment_region_results (deployment_id, cluster_id, region, outcome, started_at) SELECT id,
    $3, $2, 'running', NOW() FROM d
)
INSERT INTO placements (resource_id, cluster_id, region, deployment_id, environment_id, desired_spec)
SELECT resource_id, $3, $2, id, $5, '{"app_spec":{}}' FROM d`
	args := []any{
		resourceName, testRegion, f.clusterID, spec, f.envID, f.requestedBy, buildID,
		testRegistryHost + "/" + resourceName, testDigest,
	}
	if _, err := f.pool.Exec(context.Background(), insert, args...); err != nil {
		t.Fatalf("run build for %s: %v", resourceName, err)
	}
	// The deploy that runs a build stores it as the resource's run settings.
	res, _ := f.resourceByName(t, resourceName)
	run := &resourcev1.RunSettings{Build: &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile,
		Image: testRegistryHost + "/" + resourceName + "@" + testDigest, BuildId: new(buildID.String())}}
	if err := recordRunSettings(t.Context(), f.queries, res.ID, f.envID, run); err != nil {
		t.Fatal(err)
	}
}

func (f *deployFixture) addRunningOwned(t *testing.T) {
	t.Helper()
	f.addResource(t, planOwned, planPartial)
	buildID := f.addSucceededBuild(t, planOwned, railpackBuild, defaultBuildContext)
	f.runBuild(t, planOwned, buildID)
}

func TestPlanReportsChangedBuildInputs(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.markClustersHealthy(t)
	f.setRoutedSpec(t)
	f.addResource(t, planOwned, planPartial)
	buildID := f.addSucceededBuild(t, planOwned, "build/Dockerfile", testBuildContext)
	f.runBuild(t, planOwned, buildID)
	ownedAsLive := planFileOwnedAsLive()
	file := planFileHeader + ownedAsLive

	resp, err := plan(t, f, file, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(resp.GetOperations()) != 1 {
		t.Fatalf("operations = %v, want one update", resp.GetOperations())
	}
	op := resp.GetOperations()[0]
	if op.GetKind() != planv1.PlanOperationKind_PLAN_OPERATION_KIND_UPDATE || !op.GetNeedsDeploy() {
		t.Fatalf("operation = %v, want an update that needs a deploy", op)
	}
	changes := op.GetChanges()
	if len(changes) != 2 || changes[0].GetPath() != "context" || changes[0].GetBefore() != testBuildContext ||
		changes[1].GetPath() != "dockerfile" || changes[1].GetBefore() != "build/Dockerfile" {
		t.Fatalf("changes = %v, want context and dockerfile", changes)
	}
}

func TestPlanComparesTheBuilderOfTheDeployedBuild(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.markClustersHealthy(t)
	f.setRoutedSpec(t)
	f.addResource(t, planOwned, planPartial)
	deployed := f.addSucceededBuild(t, planOwned, railpackBuild, defaultBuildContext)
	f.runBuild(t, planOwned, deployed)
	f.addSucceededBuild(t, planOwned, testDockerfile, defaultBuildContext)
	railpackFile := planFileHeader + planFileOwnedAsLive()

	resp, err := plan(t, f, railpackFile, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(resp.GetOperations()) != 0 || len(resp.GetErrors()) != 0 {
		t.Fatalf("plan = %v, want nothing for the Railpack service the environment runs", resp)
	}

	dockerfileFile := strings.Replace(
		railpackFile,
		"    port: 8080\n",
		"    dockerfile: Dockerfile\n    port: 8080\n",
		1,
	)
	resp, err = plan(t, f, dockerfileFile, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	ops := resp.GetOperations()
	if len(ops) != 1 || !ops[0].GetNeedsDeploy() || len(ops[0].GetChanges()) != 1 {
		t.Fatalf("operations = %v, want one update that needs a deploy", ops)
	}
	change := ops[0].GetChanges()[0]
	if change.GetPath() != "dockerfile" || change.GetBefore() != "" || change.GetAfter() != testDockerfile {
		t.Fatalf("change = %v, want dockerfile set to %s", change, testDockerfile)
	}
}

func TestPlanListsNothingForAFileThatMatches(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.markClustersHealthy(t)
	f.setRoutedSpec(t)
	f.addRunningOwned(t)
	ownedAsLive := planFileOwnedAsLive()
	file := planFileHeader + ownedAsLive

	resp, err := plan(t, f, file, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(resp.GetOperations()) != 0 || len(resp.GetErrors()) != 0 {
		t.Fatalf("plan = %v, want no operations and no errors", resp)
	}
}

func TestPlanRefusesAnotherPartialsService(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedPlanWorkspace(t, f)
	file := planFileHeader + planFileSvc + planFileOwned + planFileTheirs

	resp, err := plan(t, f, file, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(resp.GetOperations()) != 0 || len(resp.GetErrors()) != 1 {
		t.Fatalf("plan = %v, want one error and no operations", resp)
	}
	planErr := resp.GetErrors()[0]
	ownedByOther := strings.Contains(planErr.GetMessage(), configplan.ErrOwnedByOtherPartial.Error())
	if planErr.GetService() != planTheirs || !ownedByOther {
		t.Fatalf("error = %v, want theirs owned by another partial", planErr)
	}
}

func TestPlanRefusesACustomDomain(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.markClustersHealthy(t)
	file := planFileHeader + strings.Replace(planFileNew, "routing: {}", "domains: [new.acme.dev]", 1)

	resp, err := plan(t, f, file, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(resp.GetOperations()) != 0 || len(resp.GetErrors()) != 1 {
		t.Fatalf("plan = %v, want one error and no operations", resp)
	}
	planErr := resp.GetErrors()[0]
	if planErr.GetService() != planNew || planErr.GetPath() != "domains" {
		t.Fatalf("error = %v, want new.acme.dev refused as a custom domain", planErr)
	}
}

func TestPlanNeedsWorkspaceRead(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	file := planFileHeader + planFileSvc
	scopes := []genDb.EntityScope{
		{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeAdmin},
	}
	_, err := plan(t, f, file, scopes)
	wantCode(t, err, connect.CodeNotFound)
}

func TestPlanRejectsAnInvalidFile(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	_, err := plan(t, f, "version: 2\n", f.workspaceReadScopes(t))
	wantCode(t, err, connect.CodeInvalidArgument)
}
