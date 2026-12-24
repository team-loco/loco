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

func TestWireValidatesBucketCORSRules(t *testing.T) {
	t.Parallel()
	origins := func(origins ...string) *deploymentv1.BucketCorsRule {
		return &deploymentv1.BucketCorsRule{Origins: origins}
	}
	headers := func(request, exposed string) *deploymentv1.BucketCorsRule {
		return &deploymentv1.BucketCorsRule{
			Origins: []string{"*"}, RequestHeaders: []string{request}, ExposedHeaders: []string{exposed},
		}
	}
	for name, tc := range map[string]struct {
		rule *deploymentv1.BucketCorsRule
		// message is part of what the caller reads; empty accepts the rule.
		message string
	}{
		"origin":             {origins("https://app.example.com"), ""},
		"port":               {origins("http://localhost:3000"), ""},
		"every website":      {origins("*"), ""},
		"subdomain wildcard": {origins("https://*.example.com"), ""},
		"port wildcard":      {origins("http://localhost:*"), ""},
		"app scheme":         {origins("capacitor://localhost"), ""},
		"no origin":          {origins(), "at least 1"},
		"with a path":        {origins("https://app.example.com/upload"), "no path"},
		"trailing slash":     {origins("https://app.example.com/"), "no path"},
		"no scheme":          {origins("app.example.com"), "scheme://host[:port]"},
		"uppercase":          {origins("https://App.example.com"), "lowercase"},
		"two wildcards":      {origins("https://*.*.example.com"), "at most one *"},
		"host and port wild": {origins("https://*.example.com:*"), "at most one *"},
		"one bad of two":     {origins("https://a.example.com", "b"), "scheme://host[:port]"},
		"headers":            {headers("content-type", "ETag"), ""},
		"any request header": {headers("*", "ETag"), ""},
		"part of a header":   {headers("x-amz-*", "ETag"), "a request header is a header name"},
		"every header read":  {headers("*", "*"), "without *"},
		"unsupported method": {
			&deploymentv1.BucketCorsRule{Origins: []string{"*"}, Methods: []string{"PATCH"}},
			"GET, HEAD, PUT, POST or DELETE",
		},
		"over a day": {
			&deploymentv1.BucketCorsRule{Origins: []string{"*"}, MaxAgeSeconds: new(int32(86401))}, "86400",
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := protovalidate.Validate(&resourcev1.UpdateResourceRequest{
				ResourceId: wireResourceID, EnvironmentId: wireEnvironmentID,
				BucketCorsRules: &resourcev1.BucketCorsRules{Rules: []*deploymentv1.BucketCorsRule{tc.rule}},
			})
			if tc.message == "" && err != nil {
				t.Fatalf("validate = %v, want the rule accepted", err)
			}
			if tc.message != "" && (err == nil || !strings.Contains(err.Error(), tc.message)) {
				t.Fatalf("validate = %v, want %q", err, tc.message)
			}
		})
	}
	tooMany := make([]*deploymentv1.BucketCorsRule, 11)
	for i := range tooMany {
		tooMany[i] = origins("*")
	}
	request := wireBucket()
	request.GetSpec().GetBucket().CorsRules = tooMany
	if err := protovalidate.Validate(request); err == nil {
		t.Fatal("11 CORS rules accepted, want at most 10")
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
	upload := func(key string, size int64) *resourcev1.CreateBucketUploadRequest {
		return &resourcev1.CreateBucketUploadRequest{
			ResourceId: wireResourceID, EnvironmentId: wireEnvironmentID, Key: key, SizeBytes: size,
		}
	}
	sign := func(first, count int32) *resourcev1.SignBucketUploadPartsRequest {
		return &resourcev1.SignBucketUploadPartsRequest{
			ResourceId: wireResourceID, EnvironmentId: wireEnvironmentID, Key: testObjectKey, UploadId: "1",
			FirstPartNumber: first, PartCount: count,
		}
	}
	for name, tc := range map[string]struct {
		message proto.Message
		valid   bool
	}{
		"upload an empty object":       {upload("photos/a..b é.png", 0), true},
		"upload the largest object":    {upload(".env", 5<<40), true},
		"upload past 5 TiB":            {upload("a", 5<<40+1), false},
		"upload to a leading slash":    {upload("/a", 1), false},
		"upload to a folder":           {upload("a/", 1), false},
		"upload to an empty segment":   {upload("a//b", 1), false},
		"upload to a parent folder":    {upload("a/../b", 1), false},
		"upload to a dot":              {upload(".", 1), false},
		"upload to 1025 bytes of name": {upload(strings.Repeat("é", 512)+"a", 1), false},
		"sign the last parts":          {sign(9901, 100), true},
		"sign past the last part":      {sign(9902, 100), false},
		"sign too many parts":          {sign(1, 101), false},
		"update rules":                 {update(wireEnvironmentID, expiryRule("tmp/", 7)), true},
		"remove every rule":            {update(wireEnvironmentID), true},
		"update without environment":   {update("", expiryRule("tmp/", 7)), false},
		"update CORS without environment": {
			&resourcev1.UpdateResourceRequest{
				ResourceId: wireResourceID, BucketCorsRules: &resourcev1.BucketCorsRules{},
			}, false,
		},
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
