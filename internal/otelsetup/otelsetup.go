// Package otelsetup installs the OpenTelemetry providers Loco's servers export their own traces and metrics with.
package otelsetup

import (
	"context"
	"fmt"
	"time"

	"go.opentelemetry.io/contrib/propagators/autoprop"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/team-loco/loco/internal/systemtenant"
)

const shutdownTimeout = 5 * time.Second

// Start installs a global tracer provider exporting over OTLP/HTTP to the endpoint the OTEL_* variables name.
func Start(ctx context.Context, serviceName, version string) (*sdktrace.TracerProvider, error) {
	exporter, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("otlp trace exporter: %w", err)
	}
	return start(ctx, serviceName, version, Sampler(), sdktrace.NewBatchSpanProcessor(exporter))
}

// StartErrorKeeping is Start with parentless spans sampled at ratio; spans left unsampled are still
// recorded, and exported when they end with an error status.
func StartErrorKeeping(
	ctx context.Context, serviceName, version string, ratio float64,
) (*sdktrace.TracerProvider, error) {
	exporter, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("otlp trace exporter: %w", err)
	}
	return start(ctx, serviceName, version, ErrorKeepingSampler(ratio),
		ErrorSpans(sdktrace.NewBatchSpanProcessor(exporter)))
}

func start(
	ctx context.Context, serviceName, version string, sampler sdktrace.Sampler, processor sdktrace.SpanProcessor,
) (*sdktrace.TracerProvider, error) {
	res, err := newResource(ctx, serviceName, version)
	if err != nil {
		return nil, err
	}
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(processor),
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sampler),
	)
	otel.SetTracerProvider(cancellationProvider{TracerProvider: provider})
	otel.SetTextMapPropagator(autoprop.NewTextMapPropagator())
	return provider, nil
}

// Stop flushes the spans provider holds and shuts it down.
func Stop(provider *sdktrace.TracerProvider) error {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := provider.Shutdown(ctx); err != nil {
		return fmt.Errorf("flush traces: %w", err)
	}
	return nil
}

// Sampler follows the parent's decision and drops client spans without one, such as background polls and watches.
func Sampler() sdktrace.Sampler {
	return sdktrace.ParentBased(rootSampler{})
}

// ErrorKeepingSampler follows a sampled parent, samples parentless spans at ratio and drops parentless
// client spans; every other span is recorded without being sampled, for ErrorSpans.
func ErrorKeepingSampler(ratio float64) sdktrace.Sampler {
	return sdktrace.ParentBased(ratioRoot{ratio: sdktrace.TraceIDRatioBased(ratio)},
		sdktrace.WithRemoteParentNotSampled(recordOnly{}),
		sdktrace.WithLocalParentNotSampled(recordOnly{}))
}

// ErrorSpans passes processor every sampled span and every recorded span that ends with an error status.
func ErrorSpans(processor sdktrace.SpanProcessor) sdktrace.SpanProcessor {
	return errorSpans{SpanProcessor: processor}
}

type errorSpans struct {
	sdktrace.SpanProcessor
}

func (p errorSpans) OnEnd(span sdktrace.ReadOnlySpan) {
	if !span.SpanContext().IsSampled() && span.Status().Code == codes.Error {
		span = sampledSpan{ReadOnlySpan: span}
	}
	p.SpanProcessor.OnEnd(span)
}

type sampledSpan struct {
	sdktrace.ReadOnlySpan
}

func (s sampledSpan) SpanContext() trace.SpanContext {
	spanContext := s.ReadOnlySpan.SpanContext()
	return spanContext.WithTraceFlags(spanContext.TraceFlags().WithSampled(true))
}

type ratioRoot struct {
	ratio sdktrace.Sampler
}

func (r ratioRoot) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	result := rootSampler{}.ShouldSample(p)
	if result.Decision == sdktrace.Drop {
		return result
	}
	if result = r.ratio.ShouldSample(p); result.Decision == sdktrace.Drop {
		result.Decision = sdktrace.RecordOnly
	}
	return result
}

func (r ratioRoot) Description() string {
	return "DropRootClientSpans+" + r.ratio.Description()
}

type recordOnly struct{}

func (recordOnly) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	return sdktrace.SamplingResult{
		Decision: sdktrace.RecordOnly, Tracestate: trace.SpanContextFromContext(p.ParentContext).TraceState(),
	}
}

func (recordOnly) Description() string {
	return "RecordOnly"
}

func newResource(ctx context.Context, serviceName, version string) (*resource.Resource, error) {
	res, err := resource.New(ctx,
		resource.WithAttributes(semconv.ServiceName(serviceName), semconv.ServiceVersion(version)),
		resource.WithFromEnv(),
		// Own telemetry stays identifiable when an external collector forwards it back
		// with a worker token; proxy ingestion must not trace itself recursively. A workspace
		// on it would make ingest reject and trace it, so an empty one replaces any from the
		// environment, which the tracer provider merges in again after this resource.
		resource.WithAttributes(
			attribute.String(systemtenant.ScopeAttribute, systemtenant.PlatformScope),
			attribute.String(systemtenant.WorkspaceAttribute, ""),
		),
		resource.WithTelemetrySDK(),
	)
	if err != nil {
		return nil, fmt.Errorf("otel resource: %w", err)
	}
	return res, nil
}

type rootSampler struct{}

func (rootSampler) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	parent := trace.SpanContextFromContext(p.ParentContext)
	if p.Kind == trace.SpanKindClient {
		return sdktrace.SamplingResult{Decision: sdktrace.Drop, Tracestate: parent.TraceState()}
	}
	return sdktrace.SamplingResult{Decision: sdktrace.RecordAndSample, Tracestate: parent.TraceState()}
}

func (rootSampler) Description() string {
	return "DropRootClientSpans"
}
