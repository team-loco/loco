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
    environments:
      staging:
        expire:
          - days: 30
      qa:
        region: us-va-1
        expire: []
`

func TestParseBuckets(t *testing.T) {
	file, err := Parse([]byte(bucketFile))
	require.NoError(t, err)

	production, err := ResolveBuckets(file, testJobProduction)
	require.NoError(t, err)
	assert.Equal(t, Bucket{Region: testRegion, Expire: []BucketExpiryRule{
		{Folder: "tmp/", Days: 7}, {Days: 365},
	}}, production["uploads"])

	staging, err := ResolveBuckets(file, testJobStaging)
	require.NoError(t, err)
	assert.Equal(t, Bucket{Region: testRegion, Expire: []BucketExpiryRule{{Days: 30}}}, staging["uploads"])

	qa, err := ResolveBuckets(file, "qa")
	require.NoError(t, err)
	assert.Equal(t, "us-va-1", qa["uploads"].Region)
	assert.Empty(t, qa["uploads"].Expire)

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

func TestBucketMaxSizeReadsInBytesAndEnvironmentsCanChangeIt(t *testing.T) {
	file := "version: 1\npartial: api\nbuckets:\n  uploads:\n    region: us-ca-1\n    maxSize: 10Gi\n" +
		"    environments:\n      staging: { maxSize: 500Mi }\n      qa: { maxSize: null }\n"
	parsed, err := Parse([]byte(file))
	require.NoError(t, err)
	assert.NoError(t, validateAgainstSchema(t, compileSchema(t), file))

	sizes := map[string]*int64{
		testJobProduction: new(int64(10 << 30)), testJobStaging: new(int64(500 << 20)), "qa": nil,
	}
	for env, want := range sizes {
		buckets, resolveErr := ResolveBuckets(parsed, env)
		require.NoError(t, resolveErr)
		got, sizeErr := buckets["uploads"].MaxSizeBytes()
		require.NoError(t, sizeErr)
		assert.Equal(t, want, got, env)
	}
	largest, err := Bucket{MaxSize: "999999Ti"}.MaxSizeBytes()
	require.NoError(t, err)
	assert.Equal(t, new(int64(999999<<40)), largest)
}

func TestParseRejectsBuckets(t *testing.T) {
	const (
		minimalBucket = "version: 1\npartial: api\nbuckets:\n  uploads:\n    region: us-ca-1\n"
		maxSizePath   = "buckets.uploads.maxSize"
	)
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
			name: "max size in bytes",
			yaml: minimalBucket + "    maxSize: \"1073741824\"\n",
			err:  ErrBucketMaxSize,
			path: maxSizePath,
		},
		{
			name: "max size in decimal units",
			yaml: minimalBucket + "    maxSize: 10G\n",
			err:  ErrBucketMaxSize,
			path: maxSizePath,
		},
		{
			name: "fractional max size",
			yaml: minimalBucket + "    maxSize: 1.5Gi\n",
			err:  ErrBucketMaxSize,
			path: maxSizePath,
		},
		{
			name: "max size too large for bytes",
			yaml: minimalBucket + "    maxSize: 9999999Ti\n",
			err:  ErrBucketMaxSize,
			path: maxSizePath,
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
	days := rules(&deploymentv1.BucketExpiryRule{}, "days").GetInt32()
	assert.EqualValues(t, 1, days.GetGte())
	assert.EqualValues(t, MaxBucketExpiryDays, days.GetLte())
	assert.EqualValues(t, maxBucketFolder, rules(&deploymentv1.BucketExpiryRule{}, "prefix").GetString().GetMaxLen())
}

func TestSizeLabel(t *testing.T) {
	labels := map[int64]string{
		10 << 30:      "10Gi",
		500 << 20:     "500Mi",
		1536 << 20:    "1536Mi",
		2 << 40:       "2Ti",
		1_000_000_000: "953.7 MiB",
		512:           "512.0 B",
	}
	for bytes, want := range labels {
		assert.Equal(t, want, SizeLabel(bytes), "%d bytes", bytes)
	}
}

func TestExpiryRuleLabel(t *testing.T) {
	assert.Equal(t, "tmp/ after 7 days", ExpiryRuleLabel(BucketExpiryRule{Folder: "tmp/", Days: 7}))
	assert.Equal(t, "every object after 1 day", ExpiryRuleLabel(BucketExpiryRule{Days: 1}))
}

func TestMaxSizeBytesRefusesAnUnvalidatedSize(t *testing.T) {
	_, err := Bucket{MaxSize: "10G"}.MaxSizeBytes()
	assert.ErrorIs(t, err, ErrBucketMaxSize)
}
