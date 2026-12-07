package otelsetup

import (
	"context"
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"

	"github.com/team-loco/loco/internal/systemtenant"
)

// recordingExporter keeps what it is asked to export.
type recordingExporter struct {
	sdkmetric.Exporter

	exported []*metricdata.ResourceMetrics
}

func (e *recordingExporter) Export(_ context.Context, metrics *metricdata.ResourceMetrics) error {
	e.exported = append(e.exported, metrics)
	return nil
}

func TestSharedMetricsLeaveOutTheReplica(t *testing.T) {
	t.Setenv(serviceNameEnv, "")
	t.Setenv(
		resourceAttrEnv,
		"service.instance.id=uid-1,service.version=v1,telemetry.sdk.version=v2,"+
			"loco.replica=api-1,k8s.pod.uid=uid-1,loco.region=r1",
	)
	exporter := &recordingExporter{}
	shared, err := newSharedMetrics(t.Context(), exporter, testServiceName, "loco-test-scope")
	if err != nil {
		t.Fatal(err)
	}
	if err = shared.Export(t.Context(), []metricdata.Metrics{{Name: "loco.test"}}); err != nil {
		t.Fatal(err)
	}
	if len(exporter.exported) != 1 {
		t.Fatalf("exported %d batches, want 1", len(exporter.exported))
	}
	sent := exporter.exported[0]
	for _, key := range replicaAttributes {
		if got := resourceValue(t, sent.Resource, string(key)); got != "" {
			t.Errorf("%s = %q, want none", key, got)
		}
	}
	for key, want := range map[string]string{
		string(semconv.ServiceNameKey): testServiceName,
		"loco.region":                  "r1",
		systemtenant.ScopeAttribute:    systemtenant.PlatformScope,
	} {
		if got := resourceValue(t, sent.Resource, key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if len(sent.ScopeMetrics) != 1 {
		t.Fatalf("scope metrics = %+v, want one scope", sent.ScopeMetrics)
	}
	if scope := sent.ScopeMetrics[0]; scope.Scope.Name != "loco-test-scope" || len(scope.Metrics) != 1 {
		t.Errorf("scope metrics = %+v, want loco.test under loco-test-scope", scope)
	}
}
