package resource

import (
	"testing"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

func TestMaxSizeLabel(t *testing.T) {
	tests := []struct {
		limit *int64
		want  string
	}{
		{limit: nil, want: "the platform's limit"},
		{limit: new(int64(10 << 30)), want: "10Gi"},
		{limit: new(int64(500 << 20)), want: "500Mi"},
		{limit: new(int64(2 << 40)), want: "2Ti"},
	}
	for _, tt := range tests {
		if got := maxSizeLabel(&deploymentv1.BucketSpec{MaxSizeBytes: tt.limit}); got != tt.want {
			t.Errorf("maxSizeLabel(%v) = %q, want %q", tt.limit, got, tt.want)
		}
	}
}
