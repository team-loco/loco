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

// replicaAttributes tell one replica of a service, or one release of it, from another.
var replicaAttributes = []attribute.Key{
	semconv.ServiceInstanceIDKey, semconv.ServiceVersionKey, semconv.K8SPodNameKey, semconv.K8SPodUIDKey,
}

// SharedMetrics exports samples that any one replica of a service takes of something every replica shares, such
// as a database, as one series: under the service's resource less the attributes that name the replica or its
// version.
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
