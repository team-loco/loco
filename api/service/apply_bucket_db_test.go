package service

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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
      S3_FORCE_PATH_STYLE: ${{ uploads.S3_FORCE_PATH_STYLE }}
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
	if !namedForSlug || !slices.Equal(spec.ExpiryRules, wantRules) {
		t.Fatalf("bucket spec = %+v, want a name after %s and rules %v", spec, applyBucket, wantRules)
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
		t.Fatalf("deployments = %v, want the service's and the bucket's %s",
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

func TestApplyGivesAServiceTheHostnameOfTheStoreItsNewBucketIsOn(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	if _, err := f.pool.Exec(
		t.Context(), `UPDATE clusters SET object_store_hostname = $1`, testStoreHostname,
	); err != nil {
		t.Fatal(err)
	}
	resp, err := applyFile(t, f, applyBucketFile, applyOptions{}, f.applyScopes(t))
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	for _, started := range resp.GetDeployments() {
		if started.GetService() != "api" {
			continue
		}
		deployment, getErr := f.queries.GetDeploymentByID(t.Context(), uuid.MustParse(started.GetDeploymentId()))
		if getErr != nil {
			t.Fatal(getErr)
		}
		if env := deployment.PlainEnv; env["S3_ENDPOINT"] != "https://"+testStoreHostname ||
			env["S3_FORCE_PATH_STYLE"] != strconv.FormatBool(true) {
			t.Fatalf("service env = %v, want path style at %s", env, testStoreHostname)
		}
		return
	}
	t.Fatalf("deployments = %v, want the service's", resp.GetDeployments())
}

func TestApplyRefusesADomainAStoreAnswersAt(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	hostname := "files." + applyAppDomain
	if _, err := f.pool.Exec(t.Context(), `
INSERT INTO clusters (name, region, provider, is_active, is_default, object_store, object_store_hostname)
VALUES ('paused', $1, 'kubernetes', false, false, true, $2)`, testRegion, hostname); err != nil {
		t.Fatal(err)
	}
	file := planFileHeader + strings.Replace(planFileNew, "routing: {}", "domains: ["+hostname+"]", 1)
	planned, err := plan(t, f, file, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if errs := planned.GetErrors(); len(errs) != 1 ||
		!strings.Contains(errs[0].GetMessage(), "reserved for a worker's S3 endpoint") {
		t.Fatalf("plan errors = %v, want the hostname refused", errs)
	}
}

func TestPlanRefusesAServiceAtAStoresHostnameUntilItsDomainChanges(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	fileAt := func(label string) string {
		domains := "domains: [" + label + "." + applyAppDomain + "]"
		return planFileHeader + strings.Replace(planFileNew, "routing: {}", domains, 1)
	}
	if _, err := applyFile(t, f, fileAt("files"), applyOptions{}, f.applyScopes(t)); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if _, err := f.pool.Exec(
		t.Context(), `UPDATE clusters SET object_store_hostname = $1`, "files."+applyAppDomain,
	); err != nil {
		t.Fatal(err)
	}
	for label, wantErrors := range map[string]int{"files": 1, "shop": 0} {
		planned, err := plan(t, f, fileAt(label), f.workspaceReadScopes(t))
		if err != nil {
			t.Fatalf("Plan at %s: %v", label, err)
		}
		if errs := planned.GetErrors(); len(errs) != wantErrors {
			t.Errorf("plan errors at %s = %v, want %d", label, errs, wantErrors)
		}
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

	changed := strings.Replace(applyBucketFile, "{ folder: tmp/, days: 7 }", "{ folder: tmp/, days: 30 }", 1)
	f.planOneBucketUpdate(t, changed, configplan.PathExpire)
	if _, err := applyFile(t, f, changed, applyOptions{}, f.applyScopes(t)); err != nil {
		t.Fatalf("Apply changed rules: %v", err)
	}
	spec := f.bucketPayload(t, bucket)
	want := []locoControllerV1.BucketExpiryRule{{Prefix: applyBucketFolder, Days: 30}}
	if !slices.Equal(spec.ExpiryRules, want) || spec.BucketName != name {
		t.Fatalf("bucket spec = %+v, want rules %v on the same bucket %s", spec, want, name)
	}
}

func TestApplySetsABucketsCORSRules(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	if _, err := applyFile(t, f, applyBucketFile, applyOptions{}, f.applyScopes(t)); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	bucket, _ := f.resourceByName(t, applyBucket)
	allowed := applyBucketFile + "    cors:\n      - origins: [" + testOrigin + "]\n"
	if _, err := applyFile(t, f, allowed, applyOptions{}, f.applyScopes(t)); err != nil {
		t.Fatalf("Apply CORS rules: %v", err)
	}
	rules := f.bucketPayload(t, bucket).CORSRules
	if len(rules) != 1 || !slices.Equal(rules[0].Origins, []string{testOrigin}) ||
		!slices.Equal(rules[0].ExposedHeaders, []string{testExposedHeader}) {
		t.Fatalf("placed CORS rules = %+v, want the file's origin with the defaults", rules)
	}
	again, err := plan(t, f, allowed, f.workspaceReadScopes(t))
	if err != nil || len(again.GetOperations()) != 0 {
		t.Fatalf("plan after apply = %v (%v), want no operations", again, err)
	}
	moved := strings.Replace(allowed, testOrigin, "https://www.example.com", 1)
	change := f.planOneBucketUpdate(t, moved, configplan.PathCORS+".1.origins")
	if change.GetBefore() != "["+testOrigin+"]" || change.GetAfter() != "[https://www.example.com]" {
		t.Fatalf("change = %v, want the old and new origin", change)
	}
	if _, err = applyFile(t, f, applyBucketFile, applyOptions{}, f.applyScopes(t)); err != nil {
		t.Fatalf("Apply without CORS rules: %v", err)
	}
	if left := f.bucketPayload(t, bucket).CORSRules; len(left) != 0 {
		t.Fatalf("CORS rules after the file dropped them = %+v, want none", left)
	}
}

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
	if purges := f.bucketPurges(t, name); purges != 1 {
		t.Fatalf("queued telemetry purges of bucket %s = %d, want 1", name, purges)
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

// bucketNameIn is the S3 name of res's bucket in environmentID, or "" when it has none there.
func (f *deployFixture) bucketNameIn(t *testing.T, res genDb.Resource, environmentID uuid.UUID) string {
	t.Helper()
	bucket, err := f.queries.GetBucket(
		t.Context(), genDb.GetBucketParams{ResourceID: res.ID, EnvironmentID: environmentID},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("get bucket: %v", err)
	}
	return bucket.BucketName
}

// bucketPurges counts the queued telemetry purges that name the bucket called name.
func (f *deployFixture) bucketPurges(t *testing.T, name string) int {
	t.Helper()
	var purges int
	if err := f.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM river_job WHERE kind = $1 AND args->'bucket_names' ? $2`, purge.Args{}.Kind(), name,
	).Scan(&purges); err != nil {
		t.Fatal(err)
	}
	return purges
}

func TestApplyAddsAnExistingBucketToASecondEnvironment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	stagingID := f.prepareStaging(t)
	applyOK(t, f, applyBucketFile, applyOptions{})
	bucket, _ := f.resourceByName(t, applyBucket)

	applyOK(t, f, applyBucketFile, applyOptions{environmentID: stagingID})
	production, staging := f.bucketNameIn(t, bucket, f.envID), f.bucketNameIn(t, bucket, stagingID)
	if staging == "" || staging == production {
		t.Fatalf("staging bucket = %q, production %q, want a bucket of its own in staging", staging, production)
	}
	wantCleanPlanIn(t, f, stagingID, applyBucketFile)
	wantCleanPlanIn(t, f, f.envID, applyBucketFile)
}

func TestApplyRemovesABucketFromOneEnvironment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	stagingID := f.prepareStaging(t)
	applyOK(t, f, applyBucketFile, applyOptions{})
	applyOK(t, f, applyBucketFile, applyOptions{environmentID: stagingID})
	bucket, _ := f.resourceByName(t, applyBucket)
	production, staging := f.bucketNameIn(t, bucket, f.envID), f.bucketNameIn(t, bucket, stagingID)

	dropped := planFileHeader + "  api:\n    image: nginx:1.27\n" +
		"    regions:\n      us-ca-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }\n"
	applyOK(t, f, dropped, applyOptions{environmentID: stagingID, confirmDestructive: true})

	if name := f.bucketNameIn(t, bucket, stagingID); name != "" {
		t.Fatalf("staging still holds bucket %s", name)
	}
	if f.bucketNameIn(t, bucket, f.envID) != production {
		t.Fatalf("production lost bucket %s", production)
	}
	if f.bucketPurges(t, staging) != 1 || f.bucketPurges(t, production) != 0 {
		t.Fatalf("purges of %s = %d and of %s = %d, want only staging's bucket purged",
			staging, f.bucketPurges(t, staging), production, f.bucketPurges(t, production))
	}
}

func TestApplyRemovesABucketWithoutARowInTheEnvironment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	stagingID := f.prepareStaging(t)
	applyOK(t, f, applyBucketFile, applyOptions{})
	applyOK(t, f, applyBucketFile, applyOptions{environmentID: stagingID})
	bucket, _ := f.resourceByName(t, applyBucket)
	staging := f.bucketNameIn(t, bucket, stagingID)
	if _, err := f.pool.Exec(t.Context(),
		`DELETE FROM buckets WHERE resource_id = $1 AND environment_id = $2`, bucket.ID, stagingID,
	); err != nil {
		t.Fatal(err)
	}

	dropped := planFileHeader + "  api:\n    image: nginx:1.27\n" +
		"    regions:\n      us-ca-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }\n"
	applyOK(t, f, dropped, applyOptions{environmentID: stagingID, confirmDestructive: true})
	if f.bucketPurges(t, staging) != 0 {
		t.Fatalf("queued purges of %s = %d, want 0", staging, f.bucketPurges(t, staging))
	}
}

func TestApplyNeedsConfirmationToDeleteObjectsSooner(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	applyOK(t, f, applyBucketFile, applyOptions{})

	sooner := strings.Replace(applyBucketFile, "{ folder: tmp/, days: 7 }", "{ folder: tmp/, days: 1 }", 1)
	planned, err := plan(t, f, sooner, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	ops := planned.GetOperations()
	want := []string{"deletes the objects under tmp/ older than 1 day; they cannot be recovered"}
	if len(ops) != 1 || !ops[0].GetDestructive() || !slices.Equal(ops[0].GetWarnings(), want) {
		t.Fatalf("operations = %v, want one destructive bucket update warning %v", ops, want)
	}
	_, err = applyFile(t, f, sooner, applyOptions{}, f.adminScopes(t))
	if unconfirmed := wantRefusal(t, err).GetUnconfirmed(); len(unconfirmed) != 1 {
		t.Fatalf("unconfirmed = %v, want the bucket update", unconfirmed)
	}
	applyOK(t, f, sooner, applyOptions{confirmDestructive: true})
}
