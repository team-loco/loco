package ingest

import (
	"context"
	"net/http"
	"testing"
	"time"

	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/team-loco/loco/internal/bearer"
)

// newLogsService is a service whose logs consumer fails with logsErr, with the reader of its metrics.
func newLogsService(t *testing.T, logsErr error) (*Service, *sdkmetric.ManualReader, *controlPlane) {
	t.Helper()
	logs, err := consumer.NewLogs(func(context.Context, plog.Logs) error { return logsErr })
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

func TestUnauthenticatedRequestsCountWithoutACluster(t *testing.T) {
	service, reader, _ := newLogsService(t, nil)

	if response := post(
		t,
		service,
		"",
		protobufContentType,
		"",
		protoBody(t),
	); response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}

	unauthenticated := attribute.String(reasonKey, "unauthenticated")
	if got := counterValue(t, reader, failedMetric, senderKey.String(""), unauthenticated); got != 1 {
		t.Fatalf("%s{unauthenticated} = %d, want 1", failedMetric, got)
	}
}

func TestOnlyControlPlaneSendersNameASendingClusterOnSystemDataPoints(t *testing.T) {
	const forged = "another-cluster"
	for name, test := range map[string]struct {
		authorization func(*controlPlane) string
		workload      bool
		keep          bool
	}{
		"worker platform metrics": {authorization: (*controlPlane).bearer},
		"worker workload metrics": {authorization: (*controlPlane).bearer, workload: true, keep: true},
		"control plane": {
			authorization: func(*controlPlane) string { return bearer.Header(testSystemToken) },
			keep:          true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			cp := newPlacedControlPlane(t)
			captured := &capturingConsumers{}
			service := newGatedService(captured.consumers(t), cp)
			admission, err := service.gate.Admit(t.Context(), test.authorization(cp))
			if err != nil {
				t.Fatal(err)
			}
			metrics := platformMetrics(time.Now(), "")
			if test.workload {
				metrics = testMetrics(time.Now())
			}
			metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).
				Attributes().PutStr(clusterAttribute, forged)

			if _, err = export(t.Context(), service, service.metricsSignal(), admission,
				pmetricotlp.NewExportRequestFromMetrics(metrics)); err != nil {
				t.Fatal(err)
			}

			stored := captured.metrics[0].ResourceMetrics().At(0)
			resourceCluster, _ := stored.Resource().Attributes().Get(clusterAttribute)
			if resourceCluster.Str() != admission.ClusterID {
				t.Fatalf(
					"resource %s = %q, want the sender %q",
					clusterAttribute,
					resourceCluster.Str(),
					admission.ClusterID,
				)
			}
			point := stored.ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0)
			value, kept := point.Attributes().Get(clusterAttribute)
			if kept != test.keep || (kept && value.Str() != forged) {
				t.Fatalf("data point %s = %q (kept %v), want kept %v", clusterAttribute, value.Str(), kept, test.keep)
			}
		})
	}
}
