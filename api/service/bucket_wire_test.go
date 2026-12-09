package service

import (
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"google.golang.org/protobuf/proto"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	domainv1 "github.com/team-loco/loco/gen/go/loco/domain/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	wireWorkspaceID   = "01a1dbb5-4966-72e2-a92b-a2560006942a"
	wireEnvironmentID = "01a1dbb5-4966-72e2-a92b-a2560006942b"
	wireResourceID    = "01a1dbb5-4966-72e2-a92b-a2560006942c"
)

func wireBucket(rules ...*deploymentv1.BucketExpiryRule) *resourcev1.CreateResourceRequest {
	return &resourcev1.CreateResourceRequest{
		WorkspaceId: wireWorkspaceID, EnvironmentId: wireEnvironmentID,
		Name: "uploads",
		Type: resourcev1.ResourceType_RESOURCE_TYPE_BUCKET,
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Bucket{
			Bucket: &deploymentv1.BucketSpec{Region: testRegion, ExpiryRules: rules},
		}},
	}
}

func expiryRule(prefix string, days int32) *deploymentv1.BucketExpiryRule {
	return &deploymentv1.BucketExpiryRule{Prefix: prefix, Days: days}
}

func TestWireValidatesBucketCreation(t *testing.T) {
	t.Parallel()
	withDomain := wireBucket()
	withDomain.Domain = &domainv1.DomainInput{
		DomainSource: domainv1.DomainSource_DOMAIN_SOURCE_APP,
		Subdomain:    new("uploads"),
		AppDomain:    new("example.com"),
	}
	serviceSpec := wireBucket()
	serviceSpec.Spec = &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Service{
		Service: &resourcev1.ServiceSpec{Regions: map[string]*resourcev1.RegionTarget{testRegion: {Enabled: true}}},
	}}
	bucketAsJob := wireBucket()
	bucketAsJob.Type = resourcev1.ResourceType_RESOURCE_TYPE_JOB
	noRegion := wireBucket()
	noRegion.Spec.GetBucket().Region = ""
	tooManyRules := make([]*deploymentv1.BucketExpiryRule, 101)
	for i := range tooManyRules {
		tooManyRules[i] = expiryRule(strings.Repeat("a", i+1)+"/", 1)
	}
	for name, tc := range map[string]struct {
		message proto.Message
		valid   bool
	}{
		"no rules":                 {wireBucket(), true},
		"rules":                    {wireBucket(expiryRule("", 365), expiryRule("tmp/", 7), expiryRule("a/b/", 30)), true},
		"most days":                {wireBucket(expiryRule("", 9999)), true},
		"with a domain":            {withDomain, false},
		"service spec":             {serviceSpec, false},
		"bucket spec on a job":     {bucketAsJob, false},
		"no region":                {noRegion, false},
		"zero days":                {wireBucket(expiryRule("tmp/", 0)), false},
		"too many days":            {wireBucket(expiryRule("tmp/", 10000)), false},
		"prefix without slash":     {wireBucket(expiryRule("tmp", 7)), false},
		"prefix with leading /":    {wireBucket(expiryRule("/tmp/", 7)), false},
		"prefix with empty folder": {wireBucket(expiryRule("tmp//", 7)), false},
		"duplicate prefix":         {wireBucket(expiryRule("tmp/", 7), expiryRule("tmp/", 30)), false},
		"two every-object rules":   {wireBucket(expiryRule("", 7), expiryRule("", 30)), false},
		"too many rules":           {wireBucket(tooManyRules...), false},
	} {
		t.Run(name, func(t *testing.T) {
			err := protovalidate.Validate(tc.message)
			if (err == nil) != tc.valid {
				t.Fatalf("validate = %v, want valid %v", err, tc.valid)
			}
		})
	}
}

func TestWireValidatesBucketUpdatesAndObjects(t *testing.T) {
	t.Parallel()
	bucket := &deploymentv1.BucketSpec{
		Region:      testRegion,
		ExpiryRules: []*deploymentv1.BucketExpiryRule{expiryRule("tmp/", 7)},
	}
	update := func(change func(*resourcev1.UpdateResourceRequest)) *resourcev1.UpdateResourceRequest {
		req := &resourcev1.UpdateResourceRequest{
			ResourceId:    wireResourceID,
			EnvironmentId: wireEnvironmentID,
			Bucket:        bucket,
		}
		change(req)
		return req
	}
	link := &resourcev1.GetBucketObjectURLRequest{
		ResourceId:    wireResourceID,
		EnvironmentId: wireEnvironmentID,
		Key:           "a.png",
	}
	keyless := &resourcev1.GetBucketObjectURLRequest{ResourceId: wireResourceID, EnvironmentId: wireEnvironmentID}
	deleteKeyless := &resourcev1.DeleteBucketObjectRequest{ResourceId: wireResourceID, EnvironmentId: wireEnvironmentID}
	list := func(prefix string, size int32) *resourcev1.ListBucketObjectsRequest {
		return &resourcev1.ListBucketObjectsRequest{
			ResourceId: wireResourceID, EnvironmentId: wireEnvironmentID, Prefix: prefix, PageSize: size,
		}
	}
	for name, tc := range map[string]struct {
		message proto.Message
		valid   bool
	}{
		"update bucket": {update(func(*resourcev1.UpdateResourceRequest) {}), true},
		"update without environment": {
			update(func(r *resourcev1.UpdateResourceRequest) { r.EnvironmentId = "" }), false,
		},
		"update bucket and regions": {
			update(func(r *resourcev1.UpdateResourceRequest) { r.Regions = &resourcev1.RegionTargets{} }), false,
		},
		"update bucket and job": {
			update(func(r *resourcev1.UpdateResourceRequest) { r.Job = &resourcev1.JobSpec{} }), false,
		},
		"list the top":                  {list("", 0), true},
		"list a folder by name start":   {list("photos/ca", 50), true},
		"list from a leading slash":     {list("/photos/", 0), false},
		"list more than a page":         {list("", 51), false},
		"link to an object":             {link, true},
		"link without a key":            {keyless, false},
		"delete without a key":          {deleteKeyless, false},
		"rotate without an environment": {&resourcev1.RotateBucketKeysRequest{ResourceId: wireResourceID}, false},
	} {
		t.Run(name, func(t *testing.T) {
			err := protovalidate.Validate(tc.message)
			if (err == nil) != tc.valid {
				t.Fatalf("validate = %v, want valid %v", err, tc.valid)
			}
		})
	}
}
