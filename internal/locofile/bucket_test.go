package locofile

import (
	"errors"
	"strings"
	"testing"

	validatepb "buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

const bucketFile = `version: 1
partial: api
buckets:
  uploads:
    region: us-ca-1
    expire:
      - folder: tmp/
        days: 7
      - days: 365
    cors:
      - origins: [https://app.example.com]
    environments:
      staging:
        expire:
          - days: 30
        cors:
          - origins: ["https://*.staging.example.com", "http://localhost:*"]
            methods: [GET, DELETE]
            requestHeaders: [content-type]
            exposedHeaders: [x-amz-meta-owner]
            maxAgeSeconds: 0
      qa:
        region: us-va-1
        expire: []
        cors: []
`

func TestParseBuckets(t *testing.T) {
	file, err := Parse([]byte(bucketFile))
	require.NoError(t, err)

	production, err := ResolveBuckets(file, testJobProduction)
	require.NoError(t, err)
	assert.Equal(t, Bucket{Region: testRegion, Expire: []BucketExpiryRule{
		{Folder: "tmp/", Days: 7}, {Days: 365},
	}, CORS: []BucketCORSRule{{Origins: []string{"https://app.example.com"}}}}, production["uploads"])

	staging, err := ResolveBuckets(file, testJobStaging)
	require.NoError(t, err)
	assert.Equal(t, Bucket{Region: testRegion, Expire: []BucketExpiryRule{{Days: 30}}, CORS: []BucketCORSRule{{
		Origins:        []string{"https://*.staging.example.com", "http://localhost:*"},
		Methods:        []string{"GET", "DELETE"},
		RequestHeaders: []string{"content-type"},
		ExposedHeaders: []string{"x-amz-meta-owner"},
		MaxAgeSeconds:  new(int32(0)),
	}}}, staging["uploads"])

	qa, err := ResolveBuckets(file, "qa")
	require.NoError(t, err)
	assert.Equal(t, "us-va-1", qa["uploads"].Region)
	assert.Empty(t, qa["uploads"].Expire)
	assert.Empty(t, qa["uploads"].CORS)

	assert.Equal(t, []string{"qa", testJobStaging}, EnvironmentNames(file))
	assert.NoError(t, validateAgainstSchema(t, compileSchema(t), bucketFile))
}

func TestBucketRuleWithAnEmptyFolderCoversEveryObject(t *testing.T) {
	file := "version: 1\npartial: api\nbuckets:\n  uploads:\n    region: us-ca-1\n" +
		"    expire: [{ folder: \"\", days: 30 }]\n"
	parsed, err := Parse([]byte(file))
	require.NoError(t, err)
	assert.Equal(t, []BucketExpiryRule{{Days: 30}}, parsed.Buckets["uploads"].Expire)
	assert.NoError(t, validateAgainstSchema(t, compileSchema(t), file))
}

func TestParseRejectsBuckets(t *testing.T) {
	const minimalBucket = "version: 1\npartial: api\nbuckets:\n  uploads:\n    region: us-ca-1\n"
	tests := []struct {
		name string
		yaml string
		err  error
		path string
		// parseOnly marks a rule the schema cannot express.
		parseOnly bool
	}{
		{
			name: "no region",
			yaml: "version: 1\npartial: api\nbuckets:\n  uploads: {}\n",
			err:  ErrBucketRegion,
			path: "buckets.uploads.region",
		},
		{
			name:      "region removed in an environment",
			yaml:      minimalBucket + "    environments:\n      qa: { region: null }\n",
			err:       ErrBucketRegion,
			path:      "buckets.uploads (environment qa).region",
			parseOnly: true,
		},
		{
			name: "folder with a leading slash",
			yaml: minimalBucket + "    expire: [{ folder: /tmp/, days: 1 }]\n",
			err:  ErrBucketFolder,
			path: "buckets.uploads.expire./tmp/.folder",
		},
		{
			name: "folder without a trailing slash",
			yaml: minimalBucket + "    expire: [{ folder: tmp, days: 1 }]\n",
			err:  ErrBucketFolder,
			path: "buckets.uploads.expire.tmp.folder",
		},
		{
			name: "zero days",
			yaml: minimalBucket + "    expire: [{ days: 0 }]\n",
			err:  ErrBucketExpiryDays,
			path: "buckets.uploads.expire.*.days",
		},
		{
			name:      "two rules for one folder",
			yaml:      minimalBucket + "    expire: [{ folder: tmp/, days: 1 }, { folder: tmp/, days: 2 }]\n",
			err:       ErrBucketFolderRepeated,
			path:      "buckets.uploads.expire.tmp/",
			parseOnly: true,
		},
		{
			name: "CORS rule without origins",
			yaml: minimalBucket + "    cors: [{ methods: [GET] }]\n",
			err:  ErrBucketOrigins,
			path: "buckets.uploads.cors.1.origins",
		},
		{
			name: "CORS origin with a path",
			yaml: minimalBucket + "    cors: [{ origins: [\"https://app.example.com/\"] }]\n",
			err:  ErrBucketOrigin,
			path: "buckets.uploads.cors.1.origins",
		},
		{
			name: "CORS method S3 has no rule for",
			yaml: minimalBucket + "    cors: [{ origins: [\"*\"], methods: [PATCH] }]\n",
			err:  ErrBucketMethod,
			path: "buckets.uploads.cors.1.methods",
		},
		{
			name: "CORS methods over the limit",
			yaml: minimalBucket + "    cors: [{ origins: [\"*\"], methods: [GET, GET, GET, GET, GET, GET] }]\n",
			err:  ErrBucketMethod,
			path: "buckets.uploads.cors.1.methods",
		},
		{
			name: "CORS request header with a partial wildcard",
			yaml: minimalBucket + "    cors: [{ origins: [\"*\"], requestHeaders: [\"x-amz-*\"] }]\n",
			err:  ErrBucketRequestHeader,
			path: "buckets.uploads.cors.1.requestHeaders",
		},
		{
			name: "every response header exposed",
			yaml: minimalBucket + "    cors: [{ origins: [\"*\"], exposedHeaders: [\"*\"] }]\n",
			err:  ErrBucketExposedHeader,
			path: "buckets.uploads.cors.1.exposedHeaders",
		},
		{
			name: "CORS answer kept over a day",
			yaml: minimalBucket + "    cors: [{ origins: [\"*\"], maxAgeSeconds: 86401 }]\n",
			err:  ErrBucketCORSAge,
			path: "buckets.uploads.cors.1.maxAgeSeconds",
		},
		{
			name:      "name a service uses",
			yaml:      minimalFile + "buckets:\n  api: { region: us-ca-1 }\n",
			err:       ErrNameTaken,
			path:      "buckets.api",
			parseOnly: true,
		},
		{
			name:      "name a job uses",
			yaml:      jobFile + "buckets:\n  nightly-backup: { region: us-ca-1 }\n",
			err:       ErrNameTaken,
			path:      "buckets.nightly-backup",
			parseOnly: true,
		},
		{
			name: "name is not a DNS label",
			yaml: strings.Replace(minimalBucket, "  uploads:", "  Uploads:", 1),
			err:  ErrInvalidName,
			path: "buckets.Uploads",
		},
		{
			name: "enabled in an environment",
			yaml: minimalBucket + "    environments:\n      qa: { enabled: false }\n",
			err:  errUnknownKey,
		},
		{
			name: "unknown key",
			yaml: minimalBucket + "    versioning: true\n",
			err:  errUnknownKey,
		},
	}
	schema := compileSchema(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.yaml))
			require.Error(t, err)
			require.ErrorIs(t, err, tt.err)
			if tt.path != "" {
				fieldErr, ok := errors.AsType[*FieldError](err)
				require.True(t, ok, "expected a FieldError, got %T: %v", err, err)
				assert.Equal(t, tt.path, fieldErr.Path)
			}
			if !tt.parseOnly {
				assert.Error(t, validateAgainstSchema(t, schema, tt.yaml))
			}
		})
	}
}

func TestBucketBoundsMatchTheProto(t *testing.T) {
	rules := func(message protoreflect.ProtoMessage, field protoreflect.Name) *validatepb.FieldRules {
		descriptor := message.ProtoReflect().Descriptor().Fields().ByName(field)
		require.NotNil(t, descriptor, "%s has no field %s", message.ProtoReflect().Descriptor().FullName(), field)
		extension, ok := proto.GetExtension(descriptor.Options(), validatepb.E_Field).(*validatepb.FieldRules)
		require.True(t, ok)
		return extension
	}
	expiryRules := rules(&deploymentv1.BucketSpec{}, "expiry_rules").GetRepeated()
	assert.EqualValues(t, MaxBucketExpiryRules, expiryRules.GetMaxItems())
	assert.EqualValues(
		t,
		MaxBucketCORSRules,
		rules(&deploymentv1.BucketSpec{}, "cors_rules").GetRepeated().GetMaxItems(),
	)
	cors := &deploymentv1.BucketCorsRule{}
	origins := rules(cors, "origins").GetRepeated()
	assert.EqualValues(t, MaxBucketOrigins, origins.GetMaxItems())
	assert.EqualValues(t, maxBucketOrigin, origins.GetItems().GetString().GetMaxLen())
	assert.EqualValues(t, MaxBucketHeaders, rules(cors, "request_headers").GetRepeated().GetMaxItems())
	assert.EqualValues(t, MaxBucketHeaders, rules(cors, "exposed_headers").GetRepeated().GetMaxItems())
	assert.EqualValues(t, MaxBucketCORSAge, rules(cors, "max_age_seconds").GetInt32().GetLte())
	days := rules(&deploymentv1.BucketExpiryRule{}, "days").GetInt32()
	assert.EqualValues(t, 1, days.GetGte())
	assert.EqualValues(t, MaxBucketExpiryDays, days.GetLte())
	assert.EqualValues(t, maxBucketFolder, rules(&deploymentv1.BucketExpiryRule{}, "prefix").GetString().GetMaxLen())
}

func TestExpiryRuleLabel(t *testing.T) {
	assert.Equal(t, "tmp/ after 7 days", ExpiryRuleLabel(BucketExpiryRule{Folder: "tmp/", Days: 7}))
	assert.Equal(t, "every object after 1 day", ExpiryRuleLabel(BucketExpiryRule{Days: 1}))
}
