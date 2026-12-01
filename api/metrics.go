package main

import (
	"context"
	"fmt"
	"log/slog"

	"connectrpc.com/connect/v2"
	"connectrpc.com/otelconnect"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/team-loco/loco/api/storemetrics"
	"github.com/team-loco/loco/internal/envconfig"
	"github.com/team-loco/loco/internal/otelsetup"
)

const (
	otlpMetricsEndpointEnv = "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT"
	meterName              = "github.com/team-loco/loco/api"
)

func newMetricsEnabled() bool {
	endpoint := envconfig.String(otlpEndpointEnv, "")
	metricsEndpoint := envconfig.String(otlpMetricsEndpointEnv, "")
	return endpoint != "" || metricsEndpoint != ""
}

func startMetrics(ctx context.Context, enabled bool, version string) (*sdkmetric.MeterProvider, error) {
	if !enabled {
		return nil, nil
	}
	return otelsetup.StartMetrics(ctx, defaultServiceName, version)
}

// startStoreMetrics exports the store metrics one replica at a time records, or returns nil while metrics are off.
func startStoreMetrics(ctx context.Context, enabled bool, version string) (*otelsetup.SharedMetrics, error) {
	if !enabled {
		return nil, nil
	}
	return otelsetup.StartSharedMetrics(ctx, defaultServiceName, version, storemetrics.Scope)
}

func stopStoreMetrics(shared *otelsetup.SharedMetrics) {
	if shared == nil {
		return
	}
	if err := shared.Stop(); err != nil {
		slog.ErrorContext(context.Background(), "failed to stop the store metrics", "error", err)
	}
}

func stopMetrics(provider *sdkmetric.MeterProvider) {
	if provider == nil {
		return
	}
	if err := otelsetup.StopMetrics(provider); err != nil {
		slog.ErrorContext(context.Background(), "failed to flush metrics", "error", err)
	}
}

// apiMeters is where the API records its metrics: provider, or nowhere while metrics are off.
func apiMeters(provider *sdkmetric.MeterProvider) metric.MeterProvider {
	if provider == nil {
		return noop.NewMeterProvider()
	}
	return provider
}

// unaryRPC is an RPC whose duration is the server's latency; a stream lasts as long as its client stays.
func unaryRPC(_ context.Context, spec connect.Spec) bool {
	return spec.StreamType == connect.StreamTypeUnary
}

// newMetricsInterceptor records rpc.server.call.duration for unary RPCs by method and status code on meters.
func newMetricsInterceptor(meters metric.MeterProvider) (connect.ServerInterceptor, error) {
	metricsInterceptor, err := otelconnect.NewServerInterceptor(
		otelconnect.WithoutTracing(),
		otelconnect.WithMeterProvider(meters),
		otelconnect.WithFilter(unaryRPC),
	)
	if err != nil {
		return nil, fmt.Errorf("metrics interceptor: %w", err)
	}
	return metricsInterceptor, nil
}
