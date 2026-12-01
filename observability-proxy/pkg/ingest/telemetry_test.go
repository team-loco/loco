package ingest

import (
	"net/http"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/team-loco/loco/internal/bearer"
)

func TestAcceptedExportsCountRecordsAndBytesForTheSendingCluster(t *testing.T) {
	service, _, cp := newTestService(t, nil)
	body := protoBody(t)

	if response := post(t, service, cp.bearer(), protobufContentType, "", body); response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}

	sender := senderKey.String(testClusterID)
	logs := attribute.String(signalKey, "logs")
	if got := counterValue(t, service, recordsMetric, sender, logs); got != 1 {
		t.Fatalf("%s = %d, want the one log record", recordsMetric, got)
	}
	if got := counterValue(t, service, bytesMetric, sender, logs); got <= 0 {
		t.Fatalf("%s = %d, want the stored records' size", bytesMetric, got)
	}
	since, ok := sinceReceived(t, service)[testClusterID]
	if !ok || since < 0 || since > time.Minute.Seconds() {
		t.Fatalf("%s = %v (reported %v), want the moment just passed", sinceReceivedMetric, since, ok)
	}
}

func TestStorageFailuresCountAsUnavailableRequestsOfTheSendingCluster(t *testing.T) {
	service, _, cp := newTestService(t, errStorageDown)

	if response := post(
		t,
		service,
		cp.bearer(),
		protobufContentType,
		"",
		protoBody(t),
	); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusServiceUnavailable)
	}

	sender := senderKey.String(testClusterID)
	refused := counterValue(t, service, failedMetric, sender,
		attribute.String(reasonKey, "storage_unavailable"), attribute.Int(statusKey, http.StatusServiceUnavailable))
	if refused != 1 {
		t.Fatalf("%s{storage_unavailable, 503} = %d, want 1", failedMetric, refused)
	}
	if got := counterValue(t, service, insertErrorsMetric, sender, attribute.String(signalKey, "logs")); got != 1 {
		t.Fatalf("%s = %d, want 1", insertErrorsMetric, got)
	}
	if _, ok := sinceReceived(t, service)[testClusterID]; ok {
		t.Fatalf("%s reports a cluster whose only export failed", sinceReceivedMetric)
	}
}

func TestUnauthenticatedRequestsCountWithoutACluster(t *testing.T) {
	service, _, _ := newTestService(t, nil)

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

	got := counterValue(t, service, failedMetric, senderKey.String(""),
		attribute.String(reasonKey, "unauthenticated"), attribute.Int(statusKey, http.StatusUnauthorized))
	if got != 1 {
		t.Fatalf("%s{unauthenticated} = %d, want 1", failedMetric, got)
	}
}

func TestOnlyControlPlaneSendersNameASendingClusterOnDataPoints(t *testing.T) {
	const forged = "another-cluster"
	for name, test := range map[string]struct {
		authorization func(*controlPlane) string
		keep          bool
	}{
		"worker cluster": {authorization: (*controlPlane).bearer, keep: false},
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

// sinceReceived returns the service's seconds-since-last-export gauge by sending cluster.
func sinceReceived(t *testing.T, service *Service) map[string]float64 {
	t.Helper()
	collected := collect(t, service)
	seconds := map[string]float64{}
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			gauge, ok := m.Data.(metricdata.Gauge[float64])
			if m.Name != sinceReceivedMetric || !ok {
				continue
			}
			for _, point := range gauge.DataPoints {
				cluster, _ := point.Attributes.Value(senderKey)
				seconds[cluster.AsString()] = point.Value
			}
		}
	}
	return seconds
}
