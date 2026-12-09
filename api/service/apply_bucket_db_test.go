package service

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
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
	if spec.BucketName != applyBucket || !slices.Equal(spec.ExpiryRules, wantRules) ||
		!strings.HasSuffix(spec.HostName, "."+applyAppDomain) {
		t.Fatalf("bucket spec = %+v, want %s with %v under %s", spec, applyBucket, wantRules, applyAppDomain)
	}

	started := resp.GetDeployments()
	if len(started) != 1 || started[0].GetService() != "api" {
		t.Fatalf("deployments = %v, want one for the service", started)
	}
	deployment, err := f.queries.GetDeploymentByID(t.Context(), uuid.MustParse(started[0].GetDeploymentId()))
	if err != nil {
		t.Fatal(err)
	}
	wantSecret := secretRef(bucketSecretName(bucket.ID, false))
	if deployment.PlainEnv["S3_ENDPOINT"] != "https://"+spec.HostName ||
		deployment.PlainEnv["S3_BUCKET"] != applyBucket || deployment.SecretEnv["S3_SECRET"] != wantSecret {
		t.Fatalf("service env = %v and secret env %v, want the new bucket's endpoint, name and secret key %s",
			deployment.PlainEnv, deployment.SecretEnv, wantSecret)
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
	host := f.bucketPayload(t, bucket).HostName

	changed := strings.Replace(applyBucketFile, "{ folder: tmp/, days: 7 }", "{ days: 30 }", 1)
	planned, err := plan(t, f, changed, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	ops := planned.GetOperations()
	if len(ops) != 1 || ops[0].GetKind() != planv1.PlanOperationKind_PLAN_OPERATION_KIND_UPDATE ||
		ops[0].GetType() != resourcev1.ResourceType_RESOURCE_TYPE_BUCKET || ops[0].GetDestructive() {
		t.Fatalf("operations = %v, want one bucket update", ops)
	}
	if _, err = applyFile(t, f, changed, applyOptions{}, f.applyScopes(t)); err != nil {
		t.Fatalf("Apply changed rules: %v", err)
	}
	spec := f.bucketPayload(t, bucket)
	want := []locoControllerV1.BucketExpiryRule{{Prefix: "", Days: 30}}
	if !slices.Equal(spec.ExpiryRules, want) || spec.HostName != host {
		t.Fatalf("bucket spec = %+v, want rules %v on the same host %s", spec, want, host)
	}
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
}
