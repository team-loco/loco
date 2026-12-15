package main

import (
	"context"

	"connectrpc.com/connect/v2"
	"github.com/rogpeppe/go-internal/testscript"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	domainv1 "github.com/team-loco/loco/gen/go/loco/domain/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	fakeBucketName      = "uploads-1a2b3c4d"
	fakeAppsDomain      = "apps.loco.test"
	fakeBucketAccessKey = "AKFAKEBUCKETKEY00001"
	fakeBucketRevealed  = "fake-bucket-revealed-value-000000000000"
)

// fakeBucket is what the fake records of bucket requests.
type fakeBucket struct {
	rotated  []*resourcev1.RotateBucketKeysRequest
	revealed []*resourcev1.RevealBucketKeysRequest
}

// cmdFakeBucket runs a bucket subcommand of fakeapi and reports whether args named one.
func cmdFakeBucket(ts *testscript.TestScript, api *fakeAPI, neg bool, args []string) bool {
	api.mu.Lock()
	defer api.mu.Unlock()
	bucket := &api.platform.bucket
	switch args[0] {
	case "bucket":
		requireArgs(ts, neg, args, 3, "fakeapi bucket <name> <region>")
		addFakeBucket(api.platform, args[1], args[2])
	case "bucket-rotated":
		requireArgs(ts, false, args, 1, "fakeapi [!] bucket-rotated")
		if neg == (len(bucket.rotated) > 0) {
			ts.Fatalf("fakeapi: RotateBucketKeys requests = %v", bucket.rotated)
		}
	case "bucket-revealed":
		requireArgs(ts, false, args, 1, "fakeapi [!] bucket-revealed")
		if neg == (len(bucket.revealed) > 0) {
			ts.Fatalf("fakeapi: RevealBucketKeys requests = %v", bucket.revealed)
		}
	default:
		return false
	}
	return true
}

// addFakeBucket adds a healthy bucket in region with two expiry rules and a 10Gi limit, addressed
// the way the API addresses one.
func addFakeBucket(platform *fakePlatform, name, region string) {
	platform.addResource(name)
	res := platform.resourceBySlug(name)
	res.Type = resourcev1.ResourceType_RESOURCE_TYPE_BUCKET
	host := fakeBucketName + ".s3." + region + "." + fakeAppsDomain
	res.Domains = []*domainv1.ResourceDomain{{EnvironmentId: fakeEnvironmentID, Domain: host}}
	res.Environments = []*resourcev1.ResourceEnvironment{{
		EnvironmentId: fakeEnvironmentID,
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Bucket{Bucket: &deploymentv1.BucketSpec{
			Region:       region,
			ExpiryRules:  []*deploymentv1.BucketExpiryRule{{Prefix: "tmp/", Days: 7}, {Days: 365}},
			MaxSizeBytes: new(int64(10 << 30)),
		}}},
	}}
	res.EnvironmentStatuses = []*resourcev1.EnvironmentStatus{
		{
			EnvironmentId:   fakeEnvironmentID,
			EnvironmentSlug: fakeEnvironmentName,
			Status:          resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY,
			Regions: []*resourcev1.RegionStatus{
				{Region: region, Status: resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY},
			},
		},
	}
}

func (s *fakeResourceService) RotateBucketKeys(
	_ context.Context,
	req *resourcev1.RotateBucketKeysRequest,
) (*resourcev1.RotateBucketKeysResponse, error) {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	s.api.platform.bucket.rotated = append(s.api.platform.bucket.rotated, req)
	return &resourcev1.RotateBucketKeysResponse{}, nil
}

func (s *fakeResourceService) RevealBucketKeys(
	_ context.Context,
	req *resourcev1.RevealBucketKeysRequest,
) (*resourcev1.RevealBucketKeysResponse, error) {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	s.api.platform.bucket.revealed = append(s.api.platform.bucket.revealed, req)
	return &resourcev1.RevealBucketKeysResponse{
		AccessKeyId:     fakeBucketAccessKey,
		SecretAccessKey: fakeBucketRevealed,
	}, nil
}

// ListResourceOutputs answers as for a caller with read on the bucket alone: every resource's
// outputs need read on the workspace, so a request without resource_id is denied.
func (s *fakeResourceService) ListResourceOutputs(
	_ context.Context,
	req *resourcev1.ListResourceOutputsRequest,
) (*resourcev1.ListResourceOutputsResponse, error) {
	if req.GetResourceId() == "" {
		return nil, connect.NewError(connect.CodePermissionDenied, "read on the workspace required")
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	resp := &resourcev1.ListResourceOutputsResponse{}
	for _, res := range s.api.platform.resources {
		if res.GetId() != req.GetResourceId() || res.GetType() != resourcev1.ResourceType_RESOURCE_TYPE_BUCKET {
			continue
		}
		region := res.GetEnvironments()[0].GetSpec().GetBucket().GetRegion()
		resp.Resources = append(resp.Resources, &resourcev1.ResourceOutputs{
			ResourceId: res.GetId(), ResourceSlug: res.GetSlug(),
			Outputs: []*resourcev1.ResourceOutput{
				{Key: "S3_ENDPOINT", Value: "https://s3." + region + "." + fakeAppsDomain, BuiltIn: true},
				{Key: "S3_REGION", Value: region, BuiltIn: true},
				{Key: "S3_BUCKET", Value: fakeBucketName, BuiltIn: true},
				{Key: "S3_ACCESS_KEY_ID", Value: fakeBucketAccessKey, BuiltIn: true},
				{Key: "S3_SECRET_ACCESS_KEY", BuiltIn: true, Secret: true},
			},
		})
	}
	return resp, nil
}
