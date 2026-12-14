package service

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/purge"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	applyBucket         = "uploads"
	applyBucketFolder   = "tmp/"
	applyBucketSection  = "buckets:\n  uploads:\n    region: us-ca-1\n    expire:\n      - { folder: tmp/, days: 7 }\n"
	applyBucketConsumer = `  api:
    image: nginx:1.27
    env:
      S3_ENDPOINT: ${{ uploads.S3_ENDPOINT }}
      S3_BUCKET: ${{ uploads.S3_BUCKET }}
      S3_SECRET: ${{ uploads.S3_SECRET_ACCESS_KEY }}
    regions:
      us-ca-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }
`
	applyBucketFile = planFileHeader + applyBucketConsumer + applyBucketSection
)

func (f *deployFixture) bucketPayload(t *testing.T, res genDb.Resource) *locoControllerV1.BucketSpec {
	t.Helper()
	placement, err := f.queries.GetResourceEnvironmentPlacement(
		t.Context(),
		genDb.GetResourceEnvironmentPlacementParams{
			EnvironmentID: f.envID, ResourceID: res.ID, ClusterID: f.clusterID,
		},
	)
	if err != nil {
		t.Fatalf("get bucket placement: %v", err)
	}
	var payload locoControllerV1.PlacementPayload
	if err = json.Unmarshal(placement.DesiredSpec, &payload); err != nil {
		t.Fatalf("decode desired spec: %v", err)
	}
	if payload.AppSpec.BucketSpec == nil {
		t.Fatalf("placement = %+v, want a bucket spec", payload.AppSpec)
	}
	return payload.AppSpec.BucketSpec
}

func TestApplyCreatesABucketBeforeTheServiceThatReadsIt(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)

	resp, err := applyFile(t, f, applyBucketFile, applyOptions{}, f.applyScopes(t))
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	bucket, found := f.resourceByName(t, applyBucket)
	if !found || bucket.Type != genDb.ResourceTypeBucket || derefString(bucket.Partial) != planPartial {
		t.Fatalf("resource = %+v found %v, want a bucket owned by %s", bucket, found, planPartial)
	}
	spec := f.bucketPayload(t, bucket)
	wantRules := []locoControllerV1.BucketExpiryRule{{Prefix: applyBucketFolder, Days: 7}}
	namedForSlug := strings.HasPrefix(spec.BucketName, applyBucket+"-")
	if !namedForSlug || !slices.Equal(spec.ExpiryRules, wantRules) || spec.QuotaBytes != testBucketCap {
		t.Fatalf("bucket spec = %+v, want a name after %s, rules %v and the platform cap %d",
			spec, applyBucket, wantRules, testBucketCap)
	}

	started := map[string]string{}
	for _, deployment := range resp.GetDeployments() {
		started[deployment.GetService()] = deployment.GetDeploymentId()
	}
	var bucketDeployment string
	if err = f.pool.QueryRow(t.Context(),
		`SELECT id::text FROM deployment_requests WHERE resource_id = $1 AND environment_id = $2`,
		bucket.ID, f.envID,
	).Scan(&bucketDeployment); err != nil {
		t.Fatalf("the bucket's one deployment: %v", err)
	}
	if len(started) != 2 || started[applyBucket] != bucketDeployment || started["api"] == "" {
		t.Fatalf("deployments = %v, want the service's and the bucket's %s, so --wait waits for both",
			resp.GetDeployments(), bucketDeployment)
	}
	deployment, err := f.queries.GetDeploymentByID(t.Context(), uuid.MustParse(started["api"]))
	if err != nil {
		t.Fatal(err)
	}
	row, err := f.queries.GetBucket(t.Context(), genDb.GetBucketParams{ResourceID: bucket.ID, EnvironmentID: f.envID})
	if err != nil {
		t.Fatal(err)
	}
	wantSecret := secretRef(bucketSecretName(bucket.ID, row.AccessKeyID))
	wantEndpoint := "https://s3." + testRegion + "." + applyAppDomain
	if deployment.PlainEnv["S3_ENDPOINT"] != wantEndpoint ||
		deployment.PlainEnv["S3_BUCKET"] != spec.BucketName || deployment.SecretEnv["S3_SECRET"] != wantSecret {
		t.Fatalf("service env = %v and secret env %v, want endpoint %s, bucket %s and secret key %s",
			deployment.PlainEnv, deployment.SecretEnv, wantEndpoint, spec.BucketName, wantSecret)
	}

	again, err := plan(t, f, applyBucketFile, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan after apply: %v", err)
	}
	if len(again.GetOperations()) != 0 || len(again.GetErrors()) != 0 {
		t.Fatalf("plan after apply = %v, want no operations", again)
	}
}

func TestApplyReplacesABucketsExpiryRules(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	if _, err := applyFile(t, f, applyBucketFile, applyOptions{}, f.applyScopes(t)); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	bucket, _ := f.resourceByName(t, applyBucket)
	name := f.bucketPayload(t, bucket).BucketName

	changed := strings.Replace(applyBucketFile, "{ folder: tmp/, days: 7 }", "{ days: 30 }", 1)
	f.planOneBucketUpdate(t, changed, configplan.PathExpire)
	if _, err := applyFile(t, f, changed, applyOptions{}, f.applyScopes(t)); err != nil {
		t.Fatalf("Apply changed rules: %v", err)
	}
	spec := f.bucketPayload(t, bucket)
	want := []locoControllerV1.BucketExpiryRule{{Prefix: "", Days: 30}}
	if !slices.Equal(spec.ExpiryRules, want) || spec.BucketName != name {
		t.Fatalf("bucket spec = %+v, want rules %v on the same bucket %s", spec, want, name)
	}
}

func TestApplySetsAndRemovesABucketsSizeLimit(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	if _, err := applyFile(t, f, applyBucketFile, applyOptions{}, f.applyScopes(t)); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	bucket, _ := f.resourceByName(t, applyBucket)

	limited := strings.Replace(applyBucketFile, "    region: us-ca-1\n", "    region: us-ca-1\n    maxSize: 2Gi\n", 1)
	change := f.planOneBucketUpdate(t, limited, configplan.PathMaxSize)
	if change.GetBefore() != "" || change.GetAfter() != "2Gi" {
		t.Fatalf("change = %v, want maxSize set to 2Gi", change)
	}
	if _, err := applyFile(t, f, limited, applyOptions{}, f.applyScopes(t)); err != nil {
		t.Fatalf("Apply limit: %v", err)
	}
	if quota := f.bucketPayload(t, bucket).QuotaBytes; quota != 2<<30 {
		t.Fatalf("quota = %d, want 2Gi", quota)
	}
	if again, err := plan(t, f, limited, f.workspaceReadScopes(t)); err != nil || len(again.GetOperations()) != 0 {
		t.Fatalf("plan after apply = %v (%v), want no operations", again, err)
	}

	if _, err := applyFile(t, f, applyBucketFile, applyOptions{}, f.applyScopes(t)); err != nil {
		t.Fatalf("Apply without a limit: %v", err)
	}
	if quota := f.bucketPayload(t, bucket).QuotaBytes; quota != testBucketCap {
		t.Fatalf("quota = %d, want the platform cap %d once the file sets none", quota, testBucketCap)
	}
}

func TestPlanRefusesABucketSizeLimitAboveTheCap(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	tooLarge := strings.Replace(applyBucketFile, "    region: us-ca-1\n", "    region: us-ca-1\n    maxSize: 6Gi\n", 1)
	planned, err := plan(t, f, tooLarge, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	refused := slices.ContainsFunc(planned.GetErrors(), func(planErr *planv1.PlanError) bool {
		return planErr.GetService() == applyBucket && planErr.GetPath() == configplan.PathMaxSize &&
			strings.Contains(planErr.GetMessage(), "6442450944 bytes is above 5Gi (5368709120 bytes)")
	})
	if !refused || len(planned.GetOperations()) != 0 {
		t.Fatalf("plan = %v, want the size limit refused with the cap", planned)
	}
}

// planOneBucketUpdate plans file and returns the one change of its one bucket update, at path.
func (f *deployFixture) planOneBucketUpdate(t *testing.T, file, path string) *planv1.FieldChange {
	t.Helper()
	planned, err := plan(t, f, file, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	ops := planned.GetOperations()
	if len(ops) != 1 || ops[0].GetKind() != planv1.PlanOperationKind_PLAN_OPERATION_KIND_UPDATE ||
		ops[0].GetType() != resourcev1.ResourceType_RESOURCE_TYPE_BUCKET || ops[0].GetDestructive() {
		t.Fatalf("operations = %v, want one bucket update", ops)
	}
	changes := ops[0].GetChanges()
	if len(changes) != 1 || changes[0].GetPath() != path {
		t.Fatalf("changes = %v, want one change of %s", changes, path)
	}
	return changes[0]
}

func TestPlanRefusesToMoveABucket(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	if _, err := applyFile(t, f, applyBucketFile, applyOptions{}, f.applyScopes(t)); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	moved := strings.Replace(applyBucketFile, "region: us-ca-1", "region: us-va-1", 1)
	planned, err := plan(t, f, moved, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	refused := slices.ContainsFunc(planned.GetErrors(), func(planErr *planv1.PlanError) bool {
		return planErr.GetService() == applyBucket && planErr.GetPath() == configplan.PathRegion &&
			strings.Contains(planErr.GetMessage(), configplan.ErrBucketRegionFixed.Error())
	})
	if !refused || len(planned.GetOperations()) != 0 {
		t.Fatalf("plan = %v, want the bucket's region refused", planned)
	}
}

func TestApplyDeletesADroppedBucketOnlyOnConfirmation(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	if _, err := applyFile(t, f, applyBucketFile, applyOptions{}, f.applyScopes(t)); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	bucket, _ := f.resourceByName(t, applyBucket)
	name := f.bucketPayload(t, bucket).BucketName
	dropped := planFileHeader + "  api:\n    image: nginx:1.27\n" +
		"    regions:\n      us-ca-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }\n"

	_, err := applyFile(t, f, dropped, applyOptions{}, f.adminScopes(t))
	refusal := wantRefusal(t, err)
	unconfirmed := refusal.GetUnconfirmed()
	if len(unconfirmed) != 1 || unconfirmed[0].GetService() != applyBucket ||
		unconfirmed[0].GetType() != resourcev1.ResourceType_RESOURCE_TYPE_BUCKET {
		t.Fatalf("unconfirmed = %v, want the bucket delete", unconfirmed)
	}
	if _, err = applyFile(t, f, dropped, applyOptions{confirmDestructive: true}, f.adminScopes(t)); err != nil {
		t.Fatalf("Apply with confirmation: %v", err)
	}
	if f.hasResource(t, applyBucket) {
		t.Fatal("the bucket survived the apply that dropped it")
	}
	var retired bool
	if err = f.pool.QueryRow(t.Context(),
		`SELECT bool_and(desired_deleted) FROM placements WHERE resource_id = $1`, bucket.ID,
	).Scan(&retired); err != nil || !retired {
		t.Fatalf("bucket placements retired = %v (%v), want every placement marked deleted", retired, err)
	}
	var purges int
	if err = f.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM river_job WHERE kind = $1 AND args->'bucket_names' ? $2`,
		purge.Args{}.Kind(), name,
	).Scan(&purges); err != nil || purges != 1 {
		t.Fatalf("queued telemetry purges of bucket %s = %d (%v), want 1", name, purges, err)
	}
}

func TestPlanImportsABucketOutsideThePartialOnlyWhenTheFileDeclaresIt(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	b.serveDomains(t, applyAppDomain)

	planned, err := plan(t, b.deployFixture, applyBucketFile, b.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	for _, op := range planned.GetOperations() {
		if op.GetService() == testBucketSlug {
			t.Fatalf("operations = %v, want none for %s, which the console made outside the partial",
				planned.GetOperations(), testBucketSlug)
		}
	}

	declared := applyBucketFile + "  " + testBucketSlug + ":\n    region: us-ca-1\n" +
		"    expire:\n      - { folder: tmp/, days: 7 }\n"
	planned, err = plan(t, b.deployFixture, declared, b.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan declaring %s: %v", testBucketSlug, err)
	}
	importsUnchanged := func(op *planv1.PlanOperation) bool {
		if op.GetService() != testBucketSlug {
			return false
		}
		return op.GetKind() == planv1.PlanOperationKind_PLAN_OPERATION_KIND_IMPORT && len(op.GetChanges()) == 0
	}
	imported := slices.ContainsFunc(planned.GetOperations(), importsUnchanged)
	if !imported {
		t.Fatalf("operations = %v, want %s imported unchanged", planned.GetOperations(), testBucketSlug)
	}
	confirmed := applyOptions{confirmImport: true}
	if _, err = applyFile(t, b.deployFixture, declared, confirmed, b.applyScopes(t)); err != nil {
		t.Fatalf("Apply with the import: %v", err)
	}
	bucket, _ := b.resourceByName(t, testBucketSlug)
	if derefString(bucket.Partial) != planPartial || b.placedBucket(t, bucket.ID).BucketName != b.name {
		t.Fatalf("bucket = %+v, want the same bucket %s owned by %s", bucket, b.name, planPartial)
	}
}
