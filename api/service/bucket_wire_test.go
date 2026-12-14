package service

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/google/uuid"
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
	serviceSpec := wireBucket()
	serviceSpec.Spec = &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Service{
		Service: &resourcev1.ServiceSpec{Regions: map[string]*resourcev1.RegionTarget{testRegion: {Enabled: true}}},
	}}
	bucketAsJob := wireBucket()
	bucketAsJob.Type = resourcev1.ResourceType_RESOURCE_TYPE_JOB
	noRegion := wireBucket()
	noRegion.Spec.GetBucket().Region = ""
	sized := func(bytes int64) *resourcev1.CreateResourceRequest {
		req := wireBucket()
		req.Spec.GetBucket().MaxSizeBytes = &bytes
		return req
	}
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
		"service spec":             {serviceSpec, false},
		"bucket spec on a job":     {bucketAsJob, false},
		"no region":                {noRegion, false},
		"a size":                   {sized(1), true},
		"zero size":                {sized(0), false},
		"negative size":            {sized(-1), false},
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

func TestWireRefusesADomainForABucket(t *testing.T) {
	t.Parallel()
	req := wireBucket()
	req.Domain = &domainv1.DomainInput{
		DomainSource: domainv1.DomainSource_DOMAIN_SOURCE_APP,
		Subdomain:    new("uploads"),
		AppDomain:    new("example.com"),
	}
	var invalid *protovalidate.ValidationError
	if err := protovalidate.Validate(req); !errors.As(err, &invalid) {
		t.Fatalf("validate = %v, want a validation error", err)
	}
	rules := make([]string, 0, len(invalid.Violations))
	for _, violation := range invalid.Violations {
		rules = append(rules, violation.Proto.GetRuleId())
	}
	if !slices.Contains(rules, "create_resource.domain_only_on_service") {
		t.Fatalf("violated rules = %v, want create_resource.domain_only_on_service", rules)
	}
}

func TestWireValidatesBucketUpdatesAndObjects(t *testing.T) {
	t.Parallel()
	update := func(environmentID string, rules ...*deploymentv1.BucketExpiryRule) *resourcev1.UpdateResourceRequest {
		return &resourcev1.UpdateResourceRequest{
			ResourceId:        wireResourceID,
			EnvironmentId:     environmentID,
			BucketExpiryRules: &resourcev1.BucketExpiryRules{Rules: rules},
		}
	}
	resize := func(environmentID string, bytes int64) *resourcev1.UpdateResourceRequest {
		return &resourcev1.UpdateResourceRequest{
			ResourceId: wireResourceID, EnvironmentId: environmentID, BucketMaxSizeBytes: &bytes,
		}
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
		"update rules":               {update(wireEnvironmentID, expiryRule("tmp/", 7)), true},
		"remove every rule":          {update(wireEnvironmentID), true},
		"update without environment": {update("", expiryRule("tmp/", 7)), false},
		"update a duplicate prefix": {
			update(wireEnvironmentID, expiryRule("tmp/", 7), expiryRule("tmp/", 30)), false,
		},
		"update a prefix that is not a folder": {update(wireEnvironmentID, expiryRule("tmp", 7)), false},
		"resize":                               {resize(wireEnvironmentID, 1<<30), true},
		"resize without environment":           {resize("", 1<<30), false},
		"resize to zero":                       {resize(wireEnvironmentID, 0), false},
		"list the top":                         {list("", 0), true},
		"list a folder by name start":          {list("photos/ca", 50), true},
		"list from a leading slash":            {list("/photos/", 0), false},
		"list more than a page":                {list("", 51), false},
		"link to an object":                    {link, true},
		"link without a key":                   {keyless, false},
		"delete without a key":                 {deleteKeyless, false},
		"rotate without an environment":        {&resourcev1.RotateBucketKeysRequest{ResourceId: wireResourceID}, false},
		"reveal without an environment":        {&resourcev1.RevealBucketKeysRequest{ResourceId: wireResourceID}, false},
	} {
		t.Run(name, func(t *testing.T) {
			err := protovalidate.Validate(tc.message)
			if (err == nil) != tc.valid {
				t.Fatalf("validate = %v, want valid %v", err, tc.valid)
			}
		})
	}
}

func TestUpdateRefusesBucketSettingsUntilBucketsExist(t *testing.T) {
	t.Parallel()
	size := int64(1 << 30)
	for name, req := range map[string]*resourcev1.UpdateResourceRequest{
		"expiry rules": {BucketExpiryRules: &resourcev1.BucketExpiryRules{}},
		"max size":     {BucketMaxSizeBytes: &size},
	} {
		if _, err := newUpdateResourceParams(uuid.Nil, req); !errors.Is(err, errBucketsUnsupported) {
			t.Errorf("%s: err = %v, want %v", name, err, errBucketsUnsupported)
		}
	}
}
