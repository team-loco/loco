package sweepers

import (
	"testing"

	"github.com/team-loco/loco/api/pkg/tracingtest"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

const testImageRetention = 1

func requireChildSpan(t *testing.T, recorder *tracetest.SpanRecorder, job trace.SpanContext, name string) {
	t.Helper()
	for _, span := range recorder.Ended() {
		if span.Name() == name && span.Parent().SpanID() == job.SpanID() {
			return
		}
	}
	t.Fatalf("no %s span under the job span", name)
}

func TestSourceSweepRecordsASpanUnderTheJob(t *testing.T) {
	recorder := tracingtest.Record(t)
	f := newSweepFixture(t)
	job := tracingtest.StartParent(t)
	if err := f.sweeper.Run(job); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	requireChildSpan(t, recorder, trace.SpanContextFromContext(job), sourceSweepSpan)
}

func TestImageSweepRecordsASpanUnderTheJob(t *testing.T) {
	recorder := tracingtest.Record(t)
	f := newImageSweepFixture(t, testImageRetention)
	job := tracingtest.StartParent(t)
	if err := f.sweeper.Run(job); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	requireChildSpan(t, recorder, trace.SpanContextFromContext(job), imageSweepSpan)
}
