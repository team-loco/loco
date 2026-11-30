package sweepers

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/team-loco/loco/api/pkg/tracingtest"
)

const testImageRetention = 1

func TestEverySweepRecordsASpanUnderTheJob(t *testing.T) {
	for name, tc := range map[string]struct {
		span string
		run  func(t *testing.T) func(context.Context) error
	}{
		"source": {sourceSweepSpan, func(t *testing.T) func(context.Context) error {
			t.Helper()
			return newSweepFixture(t).sweeper.Run
		}},
		"image": {imageSweepSpan, func(t *testing.T) func(context.Context) error {
			t.Helper()
			return newImageSweepFixture(t, testImageRetention).sweeper.Run
		}},
		"registry": {registrySweepSpan, func(t *testing.T) func(context.Context) error {
			t.Helper()
			return NewRegistrySweeper(newFixture(t).pool).Run
		}},
		"placement window": {placementWindowSweepSpan, func(t *testing.T) func(context.Context) error {
			t.Helper()
			return NewPlacementWindowSweeper(newFixture(t).pool).Run
		}},
		"cluster silence": {clusterSilenceSweepSpan, func(t *testing.T) func(context.Context) error {
			t.Helper()
			return NewClusterSilenceSweeper(newFixture(t).pool, time.Minute).Run
		}},
	} {
		t.Run(name, func(t *testing.T) {
			recorder := tracingtest.Record(t)
			run := tc.run(t)
			job := tracingtest.StartParent(t)
			if err := run(job); err != nil {
				t.Fatalf("sweep: %v", err)
			}
			want := trace.SpanContextFromContext(job).SpanID()
			for _, span := range recorder.Ended() {
				if span.Name() == tc.span && span.Parent().SpanID() == want {
					return
				}
			}
			t.Fatalf("no %s span under the job span", tc.span)
		})
	}
}
