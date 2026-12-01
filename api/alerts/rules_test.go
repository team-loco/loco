package alerts

import (
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
)

func TestGrowthAddsEachBucketsRateOverItsClippedSpan(t *testing.T) {
	end := time.Date(2026, time.December, 1, 12, 3, 0, 0, time.UTC)
	start := end.Add(-lookback)
	// Buckets of five minutes start at 11:55 and 12:00; the range covers 11:58 to 12:03.
	points := []*observabilityv1.MetricPoint{
		{Timestamp: timestamppb.New(end.Add(-8 * time.Minute)), Value: 0.5},
		{Timestamp: timestamppb.New(end.Add(-3 * time.Minute)), Value: 0.1},
	}
	if got, want := growth(points, start, end, lookback), 0.5*120+0.1*180; got != want {
		t.Fatalf("growth = %v, want %v", got, want)
	}
}

func TestFingerprintIgnoresLabelOrderAndSeparatesLabelSets(t *testing.T) {
	a := fingerprint(map[string]string{LabelName: "A", labelCluster: "x"})
	b := fingerprint(map[string]string{labelCluster: "x", LabelName: "A"})
	c := fingerprint(map[string]string{LabelName: "A", labelCluster: "xy"})
	d := fingerprint(map[string]string{LabelName: "Ax", labelCluster: "y"})
	if a != b {
		t.Errorf("same labels fingerprint %s and %s", a, b)
	}
	if a == c || c == d {
		t.Errorf("different label sets share a fingerprint: %s %s %s", a, c, d)
	}
}
