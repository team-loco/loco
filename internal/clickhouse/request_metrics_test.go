package clickhouse

import (
	"errors"
	"testing"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
)

func TestRequestMetricsRefuseAnythingButOneResource(t *testing.T) {
	for name, ids := range map[string][]string{
		"no resource":   nil,
		"two resources": {"a", "b"},
	} {
		req := &observabilityv1.QueryRequestMetricsRequest{ResourceIds: ids}
		if _, err := (&Client{}).QueryRequestMetrics(t.Context(), req, RequestMetricsLimits{}); !errors.Is(
			err, errRequestMetricsResource,
		) {
			t.Errorf("%s: err = %v, want %v", name, err, errRequestMetricsResource)
		}
	}
}
