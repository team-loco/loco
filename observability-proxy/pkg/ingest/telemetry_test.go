package ingest

import (
	"context"
	"net/http"
	"testing"
	"time"

	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/team-loco/loco/internal/bearer"
)

// newLogsService is a service whose logs consumer fails with logsErr, with the reader of its metrics.
// The consumer empties each payload, as the writer's group commit moves it into a shared insert.
func newLogsService(t *testing.T, logsErr error) (*Service, *sdkmetric.ManualReader, *controlPlane) {
	t.Helper()
	logs, err := consumer.NewLogs(func(_ context.Context, payload plog.Logs) error {
		payload.ResourceLogs().MoveAndAppendTo(plog.NewResourceLogsSlice())
		return logsErr
	})
	if err != nil {
		t.Fatal(err)
	}
	traces, err := consumer.NewTraces(func(context.Context, ptrace.Traces) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	metrics, err := consumer.NewMetrics(func(context.Context, pmetric.Metrics) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	cp := newPlacedControlPlane(t)
	service, reader := newMeteredService(Consumers{Logs: logs, Traces: traces, Metrics: metrics}, cp)
	return service, reader, cp
}

func TestAcceptedExportsCountRecordsAndBytesForTheSendingCluster(t *testing.T) {
	service, reader, cp := newLogsService(t, nil)

	if response := post(
		t,
		service,
		cp.bearer(),
		protobufContentType,
		"",
		protoBody(t),
	); response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}

	sender := senderKey.String(testClusterID)
	logs := attribute.String(signalKey, "logs")
	if got := counterValue(t, reader, recordsMetric, sender, logs); got != 1 {
		t.Fatalf("%s = %d, want the one log record", recordsMetric, got)
	}
	if got := counterValue(t, reader, bytesMetric, sender, logs); got <= 0 {
		t.Fatalf("%s = %d, want the stored records' size", bytesMetric, got)
	}
}

func TestStorageFailuresCountAsUnavailableRequestsOfTheSendingCluster(t *testing.T) {
	service, reader, cp := newLogsService(t, errStorageDown)

	response := post(t, service, cp.bearer(), protobufContentType, "", protoBody(t))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusServiceUnavailable)
	}

	sender := senderKey.String(testClusterID)
	unavailable := attribute.String(reasonKey, "storage_unavailable")
	if got := counterValue(t, reader, failedMetric, sender, unavailable); got != 1 {
		t.Fatalf("%s{storage_unavailable} = %d, want 1", failedMetric, got)
	}
	if got := counterValue(t, reader, insertErrorsMetric, sender, attribute.String(signalKey, "logs")); got != 1 {
		t.Fatalf("%s = %d, want 1", insertErrorsMetric, got)
	}
}

func TestRefusedRequestsNameOnlyAVerifiedCluster(t *testing.T) {
	service, reader, cp := newLogsService(t, nil)
	expired := bearer.Header(cp.token(time.Now().Add(-2 * testTokenLifetime)))
	unauthenticated, tokenExpired := failureReasons[ErrUnauthenticated], failureReasons[ErrTokenExpired]
	for _, authorization := range []string{"", "Bearer not-a-token", expired} {
		post(t, service, authorization, protobufContentType, "", protoBody(t))
	}

	for _, want := range []struct {
		sender, reason string
		count          int64
	}{
		{unverifiedSender, unauthenticated, 2},
		{testClusterID, tokenExpired, 1},
		{unverifiedSender, tokenExpired, 0},
	} {
		got := counterValue(
			t,
			reader,
			failedMetric,
			senderKey.String(want.sender),
			attribute.String(reasonKey, want.reason),
		)
		if got != want.count {
			t.Fatalf("%s{%s, %s} = %d, want %d", failedMetric, want.sender, want.reason, got, want.count)
		}
	}
}
