package otelsetup

import (
	"context"
	"slices"
	"testing"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
)

const (
	testServiceName = "loco-test"
	testVersion     = "sha-test"
	testTraceID     = "4bf92f3577b34da6a3ce929d0e0e4736"
	testParentSpan  = "00f067aa0ba902b7"
	serviceNameEnv  = "OTEL_SERVICE_NAME"
	resourceAttrEnv = "OTEL_RESOURCE_ATTRIBUTES"
)

func resourceValue(t *testing.T, res *resource.Resource, key string) string {
	t.Helper()
	for _, attr := range res.Attributes() {
		if string(attr.Key) == key {
			return attr.Value.AsString()
		}
	}
	return ""
}

func TestTracingResourceNamesTheService(t *testing.T) {
	tests := []struct {
		name        string
		serviceName string
		attributes  string
		want        string
	}{
		{"default", "", "", testServiceName},
		{"OTEL_SERVICE_NAME", "api-custom", "", "api-custom"},
		{"OTEL_RESOURCE_ATTRIBUTES", "", "service.name=api-attr", "api-attr"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(serviceNameEnv, tt.serviceName)
			t.Setenv(resourceAttrEnv, tt.attributes)
			res, err := newResource(t.Context(), testServiceName, testVersion)
			if err != nil {
				t.Fatal(err)
			}
			merged, err := resource.Merge(resource.Environment(), res)
			if err != nil {
				t.Fatal(err)
			}
			if got := resourceValue(t, merged, string(semconv.ServiceNameKey)); got != tt.want {
				t.Errorf("service.name = %q, want %q", got, tt.want)
			}
			if got := resourceValue(t, merged, string(semconv.ServiceVersionKey)); got != testVersion {
				t.Errorf("service.version = %q, want %q", got, testVersion)
			}
		})
	}
}

func TestRootSamplerDropsOnlyParentlessClientSpans(t *testing.T) {
	sampler := Sampler()
	traceID, err := trace.TraceIDFromHex(testTraceID)
	if err != nil {
		t.Fatal(err)
	}
	spanID, err := trace.SpanIDFromHex(testParentSpan)
	if err != nil {
		t.Fatal(err)
	}
	parent := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
	})
	withParent := trace.ContextWithSpanContext(context.Background(), parent)
	tests := []struct {
		name string
		ctx  context.Context
		kind trace.SpanKind
		want sdktrace.SamplingDecision
	}{
		{"root client", context.Background(), trace.SpanKindClient, sdktrace.Drop},
		{"root server", context.Background(), trace.SpanKindServer, sdktrace.RecordAndSample},
		{"root internal", context.Background(), trace.SpanKindInternal, sdktrace.RecordAndSample},
		{"root producer", context.Background(), trace.SpanKindProducer, sdktrace.RecordAndSample},
		{"child client", withParent, trace.SpanKindClient, sdktrace.RecordAndSample},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := sampler.ShouldSample(sdktrace.SamplingParameters{
				ParentContext: tt.ctx,
				TraceID:       traceID,
				Name:          tt.name,
				Kind:          tt.kind,
			})
			if result.Decision != tt.want {
				t.Fatalf("decision = %v, want %v", result.Decision, tt.want)
			}
		})
	}
}

func TestOwnResourceAlwaysCarriesPlatformScope(t *testing.T) {
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "loco.telemetry.scope=workload,team=platform")
	res, err := newResource(t.Context(), "loco-obs-proxy", "test")
	if err != nil {
		t.Fatal(err)
	}
	if value, ok := res.Set().Value("loco.telemetry.scope"); !ok || value.AsString() != "platform" {
		t.Fatalf("own telemetry scope = %v, present %v; want platform", value, ok)
	}
	if value, ok := res.Set().Value("team"); !ok || value.AsString() != "platform" {
		t.Fatalf("operator attribute = %v, present %v; want preserved", value, ok)
	}
}

func TestErrorKeepingSamplingExportsSampledSpansAndUnsampledFailures(t *testing.T) {
	exportedPair := []string{"insert", "ingest"}
	traceID, err := trace.TraceIDFromHex(testTraceID)
	if err != nil {
		t.Fatal(err)
	}
	spanID, err := trace.SpanIDFromHex(testParentSpan)
	if err != nil {
		t.Fatal(err)
	}
	remote := func(flags trace.TraceFlags) context.Context {
		return trace.ContextWithRemoteSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
			TraceID: traceID, SpanID: spanID, TraceFlags: flags, Remote: true,
		}))
	}
	tests := []struct {
		name   string
		ratio  float64
		parent context.Context
		failed bool
		want   []string
	}{
		{"unsampled success", 0, context.Background(), false, []string{}},
		{"unsampled failure", 0, context.Background(), true, exportedPair},
		{"sampled root", 1, context.Background(), false, exportedPair},
		{"sampled remote parent", 0, remote(trace.FlagsSampled), false, exportedPair},
		{"unsampled remote parent", 1, remote(0), false, []string{}},
		{"failure under unsampled remote parent", 1, remote(0), true, exportedPair},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exporter := tracetest.NewInMemoryExporter()
			provider := sdktrace.NewTracerProvider(
				sdktrace.WithSampler(ErrorKeepingSampler(tt.ratio)),
				sdktrace.WithSpanProcessor(ErrorSpans(sdktrace.NewSimpleSpanProcessor(exporter))),
			)
			tracer := provider.Tracer("test")
			ctx, server := tracer.Start(tt.parent, exportedPair[1], trace.WithSpanKind(trace.SpanKindServer))
			_, insert := tracer.Start(ctx, exportedPair[0])
			if tt.failed {
				insert.SetStatus(codes.Error, "storage unavailable")
				server.SetStatus(codes.Error, "storage unavailable")
			}
			insert.End()
			server.End()
			spans := exporter.GetSpans()
			got := make([]string, 0, len(spans))
			for _, span := range spans {
				got = append(got, span.Name)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("exported spans = %v, want %v", got, tt.want)
			}
		})
	}
}
