package resource

import (
	"strings"
	"testing"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func TestMaxSizeLabel(t *testing.T) {
	tests := []struct {
		limit *int64
		want  string
	}{
		{limit: nil, want: "none of its own; the organization's bucket storage limit applies"},
		{limit: new(int64(10 << 30)), want: "10Gi"},
		{limit: new(int64(500 << 20)), want: "500Mi"},
		{limit: new(int64(2 << 40)), want: "2Ti"},
		{limit: new(int64(1_000_000_000)), want: "953.7 MiB"},
	}
	for _, tt := range tests {
		if got := maxSizeLabel(&deploymentv1.BucketSpec{MaxSizeBytes: tt.limit}); got != tt.want {
			t.Errorf("maxSizeLabel(%v) = %q, want %q", tt.limit, got, tt.want)
		}
	}
	if got := maxSizeLabel(nil); got != "none of its own; the organization's bucket storage limit applies" {
		t.Errorf("maxSizeLabel(nil) = %q, want no limit of its own", got)
	}
}

func TestWriteOutputsNamesTheHiddenOutput(t *testing.T) {
	var stdout, stderr strings.Builder
	outputs := []*resourcev1.ResourceOutput{{Key: "S3_BUCKET", Value: "uploads-1a2b3c4d"}, {Key: "TOKEN", Secret: true}}
	if err := writeOutputs(&stdout, &stderr, outputs, ""); err != nil {
		t.Fatal(err)
	}
	if stdout.String() != "S3_BUCKET=uploads-1a2b3c4d\nTOKEN=\n" {
		t.Errorf("stdout = %q", stdout.String())
	}
	if stderr.String() != "TOKEN is hidden; pass --reveal to print it.\n" {
		t.Errorf("stderr = %q, want the note to name TOKEN", stderr.String())
	}
}
