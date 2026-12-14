package purge_test

import (
	"strings"
	"testing"

	"buf.build/go/protovalidate"

	telemetryv1 "github.com/team-loco/loco/gen/go/loco/telemetry/v1"
)

func TestBucketPurgeScopeNamesBuckets(t *testing.T) {
	tooMany := make([]string, 1001)
	for i := range tooMany {
		tooMany[i] = "uploads"
	}
	for name, tc := range map[string]struct {
		names []string
		valid bool
	}{
		"one bucket":      {[]string{"uploads"}, true},
		"longest name":    {[]string{strings.Repeat("a", 63)}, true},
		"most buckets":    {tooMany[:1000], true},
		"no bucket":       {nil, false},
		"too many":        {tooMany, false},
		"short name":      {[]string{"ab"}, false},
		"dotted name":     {[]string{"my.uploads"}, false},
		"uppercase name":  {[]string{"Uploads"}, false},
		"trailing hyphen": {[]string{"uploads-"}, false},
	} {
		req := &telemetryv1.PurgeRequest{Scope: &telemetryv1.PurgeRequest_Buckets{
			Buckets: &telemetryv1.BucketScope{Names: tc.names},
		}}
		if err := protovalidate.Validate(req); (err == nil) != tc.valid {
			t.Errorf("%s: validate = %v, want valid %v", name, err, tc.valid)
		}
	}
}
