package service

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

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
	if !slices.Equal(rules, []string{"create_resource.domain_only_on_service"}) {
		t.Fatalf("violated rules = %v, want only create_resource.domain_only_on_service", rules)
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
	link := &resourcev1.GetBucketObjectURLRequest{
		ResourceId:    wireResourceID,
		EnvironmentId: wireEnvironmentID,
		Key:           "a.png",
	}
	keyless := &resourcev1.GetBucketObjectURLRequest{ResourceId: wireResourceID, EnvironmentId: wireEnvironmentID}
	deleteKeyless := &resourcev1.DeleteBucketObjectRequest{ResourceId: wireResourceID, EnvironmentId: wireEnvironmentID}
	linkFor := func(lifetime time.Duration) *resourcev1.GetBucketObjectURLRequest {
		return &resourcev1.GetBucketObjectURLRequest{
			ResourceId: wireResourceID, EnvironmentId: wireEnvironmentID, Key: "a.png",
			Lifetime: durationpb.New(lifetime),
		}
	}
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
		"list the top":                         {list("", 0), true},
		"list a folder by name start":          {list("photos/ca", 50), true},
		"list from a leading slash":            {list("/photos/", 0), false},
		"list more than a page":                {list("", 51), false},
		"link to an object":                    {link, true},
		"link without a key":                   {keyless, false},
		"link for a minute":                    {linkFor(time.Minute), true},
		"link for under a minute":              {linkFor(59 * time.Second), false},
		"link for 7 days":                      {linkFor(7 * 24 * time.Hour), true},
		"link for over 7 days":                 {linkFor(7*24*time.Hour + time.Second), false},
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
