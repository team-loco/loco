package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"connectrpc.com/connect/v2"
	"connectrpc.com/otelconnect"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/team-loco/loco/gen/go/loco/agent/v1/agentv1connect"
	"github.com/team-loco/loco/internal/envconfig"
	"github.com/team-loco/loco/internal/otelsetup"
)

const (
	otlpEndpointEnv       = "OTEL_EXPORTER_OTLP_ENDPOINT"
	otlpTracesEndpointEnv = "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"
	trustTraceParentEnv   = "LOCO_TRUST_TRACE_PARENT"
	defaultServiceName    = "loco-api"
	rootPath              = "/"
)

func newTracingEnabled() bool {
	endpoint := envconfig.String(otlpEndpointEnv, "")
	tracesEndpoint := envconfig.String(otlpTracesEndpointEnv, "")
	return endpoint != "" || tracesEndpoint != ""
}

// newTrustTraceParent reports whether every external request arrives through a gateway that
// replaces client trace headers with its own.
func newTrustTraceParent() bool {
	return envconfig.Bool(trustTraceParentEnv, false)
}

func startTracing(ctx context.Context, enabled bool, version string) (*sdktrace.TracerProvider, error) {
	if !enabled {
		return nil, nil
	}
	return otelsetup.Start(ctx, defaultServiceName, version)
}

func stopTracing(provider *sdktrace.TracerProvider) {
	if provider == nil {
		return
	}
	if err := otelsetup.Stop(provider); err != nil {
		slog.ErrorContext(context.Background(), "failed to flush traces", "error", err)
	}
}

func traceHTTPRequest(r *http.Request) bool {
	switch r.URL.Path {
	case rootPath:
		return false
	case livePath, readyPath, healthPath:
		return false
	case agentv1connect.AgentServiceSyncProcedure:
		return false
	default:
		return true
	}
}

func traceStreamingRPC(_ context.Context, spec connect.Spec) bool {
	return spec.StreamType != connect.StreamTypeUnary && spec.Procedure != agentv1connect.AgentServiceSyncProcedure
}

// withServerTracing continues the caller's trace when trustParent is set; otherwise each request
// starts its own trace linked to the caller's span. Spans record an empty query.
func withServerTracing(next http.Handler, trustParent bool) http.Handler {
	handler := otelhttp.NewHandler(next, defaultServiceName,
		otelhttp.WithFilter(traceHTTPRequest),
		otelhttp.WithPublicEndpointFn(func(*http.Request) bool { return !trustParent }),
		otelhttp.WithSpanOptions(trace.WithAttributes(semconv.URLQuery(""))),
	)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := otelsetup.WithHTTPRequestContext(r.Context())
		handler.ServeHTTP(w, r.WithContext(ctx))
	})
}

func newStreamingTracingInterceptor() (connect.ServerInterceptor, error) {
	tracingInterceptor, err := otelconnect.NewServerInterceptor(
		otelconnect.WithoutMetrics(),
		otelconnect.WithFilter(traceStreamingRPC),
	)
	if err != nil {
		return nil, fmt.Errorf("tracing interceptor: %w", err)
	}
	return tracingInterceptor, nil
}
