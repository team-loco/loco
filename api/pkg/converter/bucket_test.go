package converter

import (
	"slices"
	"testing"

	genDb "github.com/team-loco/loco/api/gen/db"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func testBucketSpec() *deploymentv1.BucketSpec {
	return &deploymentv1.BucketSpec{
		Region: testRegion,
		ExpiryRules: []*deploymentv1.BucketExpiryRule{
			{Prefix: "", Days: 365},
			{Prefix: "tmp/", Days: 7},
		},
	}
}

func TestBucketSpecRoundTripsThroughStorage(t *testing.T) {
	bucket := testBucketSpec()
	stored, err := protojson.Marshal(bucket)
	if err != nil {
		t.Fatal(err)
	}
	resourceSpec, err := DeserializeResourceSpec(stored, genDb.ResourceTypeBucket)
	if err != nil {
		t.Fatalf("DeserializeResourceSpec: %v", err)
	}
	if !proto.Equal(resourceSpec.GetBucket(), bucket) {
		t.Errorf("resource spec = %v, want %v", resourceSpec.GetBucket(), bucket)
	}
	deploymentSpec, err := DeserializeDeploymentSpec(stored, genDb.ResourceTypeBucket)
	if err != nil {
		t.Fatalf("DeserializeDeploymentSpec: %v", err)
	}
	if !proto.Equal(deploymentSpec.GetBucket(), bucket) {
		t.Errorf("deployment spec = %v, want %v", deploymentSpec.GetBucket(), bucket)
	}
}

func TestBucketExpiryRulesReachTheController(t *testing.T) {
	want := []locoControllerV1.BucketExpiryRule{{Prefix: "", Days: 365}, {Prefix: "tmp/", Days: 7}}
	if got := ProtoToBucketExpiryRules(testBucketSpec().GetExpiryRules()); !slices.Equal(got, want) {
		t.Errorf("expiry rules = %v, want %v", got, want)
	}
}
