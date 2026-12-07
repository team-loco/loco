package otelsetup

import (
	"context"
	"fmt"
	"slices"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
)

// replicaKey names the replica, its pod name, in Loco's own telemetry.
const replicaKey = attribute.Key("loco.replica")

// replicaAttributes tell one replica or release of a service from another.
var replicaAttributes = []attribute.Key{
	semconv.ServiceInstanceIDKey, semconv.ServiceVersionKey, semconv.TelemetrySDKVersionKey,
	replicaKey, semconv.K8SPodUIDKey,
}

// SharedMetrics exports samples of something every replica shares as one series, without replicaAttributes.
type SharedMetrics struct {
	exporter sdkmetric.Exporter
	resource *resource.Resource
	scope    instrumentation.Scope
}

// StartSharedMetrics exports over OTLP/HTTP, like StartMetrics, under scope.
func StartSharedMetrics(ctx context.Context, serviceName, scope string) (*SharedMetrics, error) {
	exporter, err := otlpmetrichttp.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("otlp metric exporter: %w", err)
	}
	return newSharedMetrics(ctx, exporter, serviceName, scope)
}

func newSharedMetrics(
	ctx context.Context, exporter sdkmetric.Exporter, serviceName, scope string,
) (*SharedMetrics, error) {
	res, err := newResource(ctx, serviceName, "")
	if err != nil {
		return nil, err
	}
	shared, _ := res.Set().Filter(func(kv attribute.KeyValue) bool {
		return !slices.Contains(replicaAttributes, kv.Key)
	})
	return &SharedMetrics{
		exporter: exporter,
		resource: resource.NewWithAttributes(res.SchemaURL(), shared.ToSlice()...),
		scope:    instrumentation.Scope{Name: scope},
	}, nil
}

// Export sends metrics at once.
func (s *SharedMetrics) Export(ctx context.Context, metrics []metricdata.Metrics) error {
	err := s.exporter.Export(ctx, &metricdata.ResourceMetrics{
		Resource:     s.resource,
		ScopeMetrics: []metricdata.ScopeMetrics{{Scope: s.scope, Metrics: metrics}},
	})
	if err != nil {
		return fmt.Errorf("export shared metrics: %w", err)
	}
	return nil
}

// Stop shuts the exporter down.
func (s *SharedMetrics) Stop() error {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := s.exporter.Shutdown(ctx); err != nil {
		return fmt.Errorf("stop shared metrics: %w", err)
	}
	return nil
}
