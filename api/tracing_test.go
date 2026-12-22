package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river/rivertype"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/team-loco/loco/api/pkg/tracingtest"
	"github.com/team-loco/loco/gen/go/loco/agent/v1/agentv1connect"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/gen/go/loco/config/v1/configv1connect"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/gen/go/loco/deployment/v1/deploymentv1connect"
	"github.com/team-loco/loco/internal/otelsetup"
)

const (
	testTraceID     = "4bf92f3577b34da6a3ce929d0e0e4736"
	testParentSpan  = "00f067aa0ba902b7"
	testTraceparent = "00-" + testTraceID + "-" + testParentSpan + "-00"
	testVersion     = "sha-test"
	otlpTracesPath  = "/v1/traces"
)

func recordGlobalSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	sampler := otelsetup.Sampler()
	return tracingtest.Record(t, sdktrace.WithSampler(sampler))
}

func TestNewAPIConfigEnablesTracingWithAnOTLPEndpoint(t *testing.T) {
	tests := []struct {
		name string
		env  string
		want bool
	}{
		{"no endpoint", "", false},
		{"shared endpoint", otlpEndpointEnv, true},
		{"traces endpoint", otlpTracesEndpointEnv, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearAPIConfigEnv(t)
			if tt.env != "" {
				t.Setenv(tt.env, "http://collector.loco.test:4318")
			}
			if got := newAPIConfig().TracingEnabled; got != tt.want {
				t.Fatalf("tracing enabled = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestNewAPIConfigTrustsTraceParentOnlyWhenAsked(t *testing.T) {
	clearAPIConfigEnv(t)
	if newAPIConfig().TrustTraceParent {
		t.Fatal("trace parent trusted by default")
	}
	t.Setenv(trustTraceParentEnv, "true")
	if !newAPIConfig().TrustTraceParent {
		t.Fatal("trace parent not trusted with " + trustTraceParentEnv)
	}
}

func TestStartTracingDisabledInstallsNothing(t *testing.T) {
	previous := otel.GetTracerProvider()
	provider, err := startTracing(t.Context(), false, testVersion)
	if err != nil {
		t.Fatal(err)
	}
	if provider != nil {
		t.Fatal("startTracing returned a provider while disabled")
	}
	if otel.GetTracerProvider() != previous {
		t.Fatal("startTracing replaced the global tracer provider while disabled")
	}
}

func TestStartTracingExportsOverOTLP(t *testing.T) {
	var exported atomic.Int32
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == otlpTracesPath {
			exported.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(collector.Close)
	t.Setenv(otlpEndpointEnv, collector.URL)
	recordGlobalSpans(t)

	provider, err := startTracing(t.Context(), true, testVersion)
	if err != nil {
		t.Fatal(err)
	}
	recorder := tracetest.NewSpanRecorder()
	provider.RegisterSpanProcessor(recorder)
	ctx, span := otel.Tracer("test").Start(t.Context(), "work", trace.WithSpanKind(trace.SpanKindServer))
	ctx, cancel := context.WithCancelCause(ctx)
	cancel(fmt.Errorf("job stopped during API shutdown: %w", context.Canceled))
	err = (telemetry{}).riverMiddleware().Work(ctx, &rivertype.JobRow{Kind: "purge"},
		func(ctx context.Context) error { return ctx.Err() })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("job error = %v, want cancellation", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, collector.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := purgeTransport().RoundTrip(req)
	if response != nil {
		if closeErr := response.Body.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("purge HTTP error = %v, want cancellation", err)
	}
	for _, name := range []string{"river.work", http.MethodGet} {
		found := false
		for _, recorded := range recorder.Ended() {
			if recorded.Name() == name {
				found = true
				if !strings.Contains(recorded.Status().Description, "job stopped during API shutdown") {
					t.Errorf("%s status = %+v, want the shutdown reason", name, recorded.Status())
				}
			}
		}
		if !found {
			t.Errorf("%s recorded no span", name)
		}
	}
	span.End()
	stopTracing(provider)
	if exported.Load() == 0 {
		t.Fatal("no spans reached the OTLP endpoint")
	}
}

type tracedAgent struct {
	agentv1connect.UnimplementedAgentServiceHandler
}

type queryTracedConfig struct {
	configv1connect.UnimplementedConfigServiceHandler
	tracer *otelpgx.Tracer
}

func (s *queryTracedConfig) GetConfig(
	ctx context.Context, _ *configv1.GetConfigRequest,
) (*configv1.GetConfigResponse, error) {
	trace.SpanFromContext(ctx).SetAttributes(attribute.Bool("handler.reached", true))
	// Exercise pgx's real tracing callbacks without executing a database query.
	queryCtx := s.tracer.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: "SELECT 1"})
	s.tracer.TraceQueryEnd(queryCtx, nil, pgx.TraceQueryEndData{})
	return &configv1.GetConfigResponse{}, nil
}

func TestUnaryRPCRetainsRecordingSpanForDatabaseTracing(t *testing.T) {
	recorder := recordGlobalSpans(t)
	srv := newTracedServer(t, noop.NewMeterProvider(), &queryTracedConfig{tracer: otelpgx.NewTracer()}, false)
	transport := connecthttp.NewTransport(srv.Client(), srv.URL)
	client := configv1connect.NewConfigServiceClient(connect.NewClient(transport))
	if _, err := client.GetConfig(t.Context(), &configv1.GetConfigRequest{}); err != nil {
		t.Fatal(err)
	}
	var rpcSpan, querySpan sdktrace.ReadOnlySpan
	for _, span := range recorder.Ended() {
		switch span.Name() {
		case configv1connect.ConfigServiceGetConfigProcedure[1:]:
			rpcSpan = span
		case "SELECT":
			querySpan = span
		}
	}
	if rpcSpan == nil || querySpan == nil {
		t.Fatalf("recorded spans = %v, want the RPC and its database query", spanNames(recorder.Ended()))
	}
	if !slices.Contains(rpcSpan.Attributes(), attribute.Bool("handler.reached", true)) {
		t.Errorf("RPC span lost the handler's attributes: %v", rpcSpan.Attributes())
	}
	if querySpan.Parent().SpanID() != rpcSpan.SpanContext().SpanID() {
		t.Errorf("database query parent = %s, want RPC %s", querySpan.Parent().SpanID(), rpcSpan.SpanContext().SpanID())
	}
	t.Logf("Recorded handler attributes and database query under RPC: %v", spanNames(recorder.Ended()))
}

func newTracedServer(
	t *testing.T, meters metric.MeterProvider, config configv1connect.ConfigServiceHandler, trustParent bool,
) *httptest.Server {
	t.Helper()
	streamTracing, err := newStreamingTracingInterceptor()
	if err != nil {
		t.Fatal(err)
	}
	unaryTelemetry, err := newUnaryTelemetryInterceptor(meters)
	if err != nil {
		t.Fatal(err)
	}
	base := connect.NewServer(streamTracing, unaryTelemetry)
	authenticated := connect.NewServer(streamTracing, unaryTelemetry)
	configv1connect.RegisterConfigServiceHandler(base, config)
	agentv1connect.RegisterAgentServiceHandler(base, &tracedAgent{})
	deploymentv1connect.RegisterDeploymentServiceHandler(
		authenticated, deploymentv1connect.UnimplementedDeploymentServiceHandler{},
	)
	mux := http.NewServeMux()
	mux.HandleFunc(rootPath, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc(livePath, liveHandler)
	mux.HandleFunc(readyPath, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mountRPCServers(mux, base, authenticated)
	tracedMux := withServerTracing(mux, trustParent)
	srv := httptest.NewUnstartedServer(tracedMux)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func TestRPCSpanStartsItsOwnTraceAndLinksTheCaller(t *testing.T) {
	recorder := recordGlobalSpans(t)
	srv := newTracedServer(t, noop.NewMeterProvider(), &publicConfig{}, false)
	transport := connecthttp.NewTransport(srv.Client(), srv.URL)
	client := configv1connect.NewConfigServiceClient(connect.NewClient(transport))
	ctx, info := connect.NewClientContext(t.Context())
	info.RequestHeader().Set("traceparent", testTraceparent)
	if _, err := client.GetConfig(ctx, &configv1.GetConfigRequest{}); err != nil {
		t.Fatal(err)
	}

	spans := recorder.Ended()
	var httpSpan, rpcSpan sdktrace.ReadOnlySpan
	for _, span := range spans {
		switch span.Name() {
		case configv1connect.ConfigServiceGetConfigProcedure[1:]:
			rpcSpan = span
		default:
			httpSpan = span
		}
	}
	if len(spans) != 2 || rpcSpan == nil || httpSpan == nil {
		t.Fatalf("spans = %v, want one HTTP span and one RPC span", spanNames(spans))
	}
	if httpSpan.Parent().IsValid() || httpSpan.SpanContext().TraceID().String() == testTraceID {
		t.Errorf("HTTP span joined the caller's trace %s instead of starting its own", testTraceID)
	}
	links := httpSpan.Links()
	if len(links) != 1 || links[0].SpanContext.SpanID().String() != testParentSpan {
		t.Errorf("HTTP span links = %v, want the caller's span %s", links, testParentSpan)
	}
	rpcParent := rpcSpan.Parent().SpanID()
	httpSpanID := httpSpan.SpanContext().SpanID()
	if rpcParent != httpSpanID {
		t.Errorf("RPC span parent = %s, want the HTTP span %s", rpcParent, httpSpanID)
	}
}

func TestRPCSpanContinuesTheCallerWhenItsParentIsTrusted(t *testing.T) {
	recorder := recordGlobalSpans(t)
	srv := newTracedServer(t, noop.NewMeterProvider(), &publicConfig{}, true)
	transport := connecthttp.NewTransport(srv.Client(), srv.URL)
	client := configv1connect.NewConfigServiceClient(connect.NewClient(transport))
	ctx, info := connect.NewClientContext(t.Context())
	info.RequestHeader().Set("traceparent", "00-"+testTraceID+"-"+testParentSpan+"-01")
	if _, err := client.GetConfig(ctx, &configv1.GetConfigRequest{}); err != nil {
		t.Fatal(err)
	}

	spans := recorder.Ended()
	if len(spans) != 2 {
		t.Fatalf("spans = %v, want one HTTP span and one RPC span", spanNames(spans))
	}
	for _, span := range spans {
		if got := span.SpanContext().TraceID().String(); got != testTraceID {
			t.Errorf("%s trace = %s, want the caller's trace %s", span.Name(), got, testTraceID)
		}
		if len(span.Links()) != 0 {
			t.Errorf("%s links = %v, want none", span.Name(), span.Links())
		}
	}
	for _, span := range spans {
		isRPC := span.Name() == configv1connect.ConfigServiceGetConfigProcedure[1:]
		if !isRPC && span.Parent().SpanID().String() != testParentSpan {
			t.Errorf("HTTP span parent = %s, want the caller's span %s", span.Parent().SpanID(), testParentSpan)
		}
	}
}

func TestServerSpansOmitTheQuery(t *testing.T) {
	recorder := recordGlobalSpans(t)
	const query = "value=visitor-data"
	var received string
	srv := httptest.NewServer(withServerTracing(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		received = r.URL.RawQuery
	}), false))
	t.Cleanup(srv.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/page?"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := resp.Body.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	srv.Close()
	if received != query {
		t.Errorf("handler query = %q, want %q", received, query)
	}
	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("spans = %v, want one HTTP span", spanNames(spans))
	}
	for _, attr := range spans[0].Attributes() {
		if strings.Contains(attr.Value.String(), "visitor-data") {
			t.Errorf("span attribute %s = %q holds the query", attr.Key, attr.Value.String())
		}
	}
}

func TestUntracedRoutesRecordNoSpans(t *testing.T) {
	recorder := recordGlobalSpans(t)
	srv := newTracedServer(t, noop.NewMeterProvider(), &publicConfig{}, false)
	for _, path := range []string{rootPath, livePath, readyPath, healthPath} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
	}
	transport := connecthttp.NewTransport(srv.Client(), srv.URL)
	agent := agentv1connect.NewAgentServiceClient(connect.NewClient(transport))
	stream, err := agent.Sync(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if closeErr := stream.CloseSend(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if _, recvErr := stream.Receive(); connect.CodeOf(recvErr) != connect.CodeUnimplemented {
		t.Fatalf("sync error = %v, want the handler's unimplemented error", recvErr)
	}
	if spans := recorder.Ended(); len(spans) != 0 {
		t.Fatalf("spans = %v, want none", spanNames(spans))
	}
}

func spanNames(spans []sdktrace.ReadOnlySpan) []string {
	names := make([]string, 0, len(spans))
	for _, span := range spans {
		names = append(names, span.Name())
	}
	return names
}

func TestOutboundHTTPClientPropagatesTraceContext(t *testing.T) {
	tracingtest.Record(t)
	server := tracingtest.NewHeaderServer(t, http.StatusNoContent)
	ctx := tracingtest.StartParent(t)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := newOutboundHTTPClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := resp.Body.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	tracingtest.AssertContinues(t, server.Traceparent(), ctx)
}

func TestOnlyUnaryRPCsRecordCallDuration(t *testing.T) {
	recorder := recordGlobalSpans(t)
	reader := sdkmetric.NewManualReader()
	srv := newTracedServer(t, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), &publicConfig{}, false)
	transport := connecthttp.NewTransport(srv.Client(), srv.URL)
	client := configv1connect.NewConfigServiceClient(connect.NewClient(transport))
	if _, err := client.GetConfig(t.Context(), &configv1.GetConfigRequest{}); err != nil {
		t.Fatal(err)
	}
	stream, err := agentv1connect.NewAgentServiceClient(connect.NewClient(transport)).Sync(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := stream.CloseSend(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if _, recvErr := stream.Receive(); connect.CodeOf(recvErr) != connect.CodeUnimplemented {
		t.Fatalf("sync error = %v, want the handler's unimplemented error", recvErr)
	}
	if closeErr := stream.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	watch, err := deploymentv1connect.NewDeploymentServiceClient(connect.NewClient(transport)).
		WatchDeployment(t.Context(), &deploymentv1.WatchDeploymentRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, recvErr := watch.Receive(); connect.CodeOf(recvErr) != connect.CodeUnimplemented {
		t.Fatalf("watch error = %v, want the handler's unimplemented error", recvErr)
	}
	if closeErr := watch.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	watchName := deploymentv1connect.DeploymentServiceWatchDeploymentProcedure[1:]
	if !slices.Contains(spanNames(recorder.Ended()), watchName) {
		t.Errorf("recorded spans = %v, want the streaming RPC %s", spanNames(recorder.Ended()), watchName)
	}

	var collected metricdata.ResourceMetrics
	if err = reader.Collect(t.Context(), &collected); err != nil {
		t.Fatal(err)
	}
	methods := map[string][]string{}
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			histogram, ok := m.Data.(metricdata.Histogram[float64])
			if !ok {
				continue
			}
			for _, point := range histogram.DataPoints {
				method, _ := point.Attributes.Value("rpc.method")
				methods[m.Name] = append(methods[m.Name], method.AsString())
			}
		}
	}
	want := []string{configv1connect.ConfigServiceGetConfigProcedure[1:]}
	if got := methods["rpc.server.call.duration"]; !slices.Equal(got, want) {
		t.Errorf("rpc.server.call.duration methods = %q, want only the unary %q", got, want)
	}
}
