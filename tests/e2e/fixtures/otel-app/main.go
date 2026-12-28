package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const (
	listenAddr        = ":8080"
	readHeaderTimeout = 5 * time.Second
	shutdownTimeout   = 10 * time.Second
	callTimeout       = 5 * time.Second
	// calledHost is unreadyApp in tests/e2e/telemetry/observability_test.go.
	calledHost               = "e2e-unready-app"
	tracerName               = "github.com/team-loco/loco/tests/e2e/fixtures/otel-app"
	forgedSpanName           = "forged-workspace-span"
	startSpanName            = "otel-app.start"
	forgedWorkspaceAttribute = "loco.workspace.id"
	forgedWorkspaceID        = "forged-workspace"
	forgedOrgAttribute       = "loco.organization.id"
	forgedOrganizationID     = "forged-organization"
	envOTLPEndpoint          = "OTEL_EXPORTER_OTLP_ENDPOINT"
)

type app struct {
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
	logger     *slog.Logger
	// start is a stored span every request links to, so the e2e suite can check GetTrace resolves it.
	start trace.SpanContext
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("otel-app stopped", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	res, err := resource.New(ctx, resource.WithFromEnv(), resource.WithTelemetrySDK())
	if err != nil {
		return fmt.Errorf("build resource: %w", err)
	}
	provider, err := newProvider(ctx, res)
	if err != nil {
		return err
	}
	forgedWorkspace := attribute.String(forgedWorkspaceAttribute, forgedWorkspaceID)
	forgedOrganization := attribute.String(forgedOrgAttribute, forgedOrganizationID)
	forgedOverride := resource.NewSchemaless(forgedWorkspace, forgedOrganization)
	forgedRes, err := resource.Merge(res, forgedOverride)
	if err != nil {
		return fmt.Errorf("build forged resource: %w", err)
	}
	alwaysSample := sdktrace.WithSampler(sdktrace.AlwaysSample())
	forgedProvider, err := newProvider(ctx, forgedRes, alwaysSample)
	if err != nil {
		return err
	}
	defer shutdown(logger, provider, forgedProvider)

	forgedTracer := forgedProvider.Tracer(tracerName)
	_, forgedSpan := forgedTracer.Start(ctx, forgedSpanName)
	forgedSpan.End()

	tracer := provider.Tracer(tracerName)
	_, startSpan := tracer.Start(ctx, startSpanName)
	startSpan.End()
	a := &app{
		tracer:     tracer,
		propagator: propagation.TraceContext{},
		logger:     logger,
		start:      startSpan.SpanContext(),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	mux.HandleFunc("GET /status/{code}", status)
	mux.HandleFunc("GET /call", a.call)
	mux.HandleFunc("GET /", a.serve)
	server := &http.Server{Addr: listenAddr, Handler: mux, ReadHeaderTimeout: readHeaderTimeout}

	serveErr := make(chan error, 1)
	go func() { serveErr <- server.ListenAndServe() }()
	otlpEndpoint := os.Getenv(envOTLPEndpoint)
	logger.Info("otel-app listening", "addr", listenAddr, "otlp_endpoint", otlpEndpoint)

	select {
	case err := <-serveErr:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("shut down server: %w", err)
	}
	return nil
}

func newProvider(
	ctx context.Context,
	res *resource.Resource,
	extra ...sdktrace.TracerProviderOption,
) (*sdktrace.TracerProvider, error) {
	exporter, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("create otlp exporter: %w", err)
	}
	batcher := sdktrace.WithBatcher(exporter)
	withResource := sdktrace.WithResource(res)
	options := append([]sdktrace.TracerProviderOption{batcher, withResource}, extra...)
	return sdktrace.NewTracerProvider(options...), nil
}

func shutdown(logger *slog.Logger, providers ...*sdktrace.TracerProvider) {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	for _, provider := range providers {
		if err := provider.Shutdown(ctx); err != nil {
			logger.Error("shut down tracer provider", "error", err)
		}
	}
}

// The fixed link target lets the e2e suite check that GetTrace returns span links.
var (
	linkedTraceID = trace.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	linkedSpanID  = trace.SpanID{1, 2, 3, 4, 5, 6, 7, 8}
)

func healthz(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
}

// status answers with the status code in its path, for the e2e suite's error traffic.
func status(w http.ResponseWriter, r *http.Request) {
	code, err := strconv.Atoi(r.PathValue("code"))
	if err != nil || code < http.StatusOK || code > 599 {
		http.Error(w, "status must be 200 to 599", http.StatusBadRequest)
		return
	}
	w.WriteHeader(code)
}

// call requests calledHost inside a client span that names it.
func (a *app) call(w http.ResponseWriter, r *http.Request) {
	parent := a.propagator.Extract(r.Context(), propagation.HeaderCarrier(r.Header))
	ctx, span := a.tracer.Start(parent, "GET", trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("server.address", calledHost)))
	defer span.End()
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+calledHost+"/", nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.propagator.Inject(ctx, propagation.HeaderCarrier(request.Header))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		return
	}
	if err := response.Body.Close(); err != nil {
		a.logger.Error("close response", "error", err)
	}
}

func (a *app) serve(w http.ResponseWriter, r *http.Request) {
	carrier := propagation.HeaderCarrier(r.Header)
	parent := a.propagator.Extract(r.Context(), carrier)
	spanName := r.Method + " " + r.URL.Path
	kind := trace.WithSpanKind(trace.SpanKindServer)
	method := attribute.String("http.request.method", r.Method)
	path := attribute.String("url.path", r.URL.Path)
	attributes := trace.WithAttributes(method, path)
	_, span := a.tracer.Start(parent, spanName, kind, attributes)
	defer span.End()
	span.AddLink(trace.Link{
		SpanContext: trace.NewSpanContext(trace.SpanContextConfig{
			TraceID: linkedTraceID,
			SpanID:  linkedSpanID,
		}),
		Attributes: []attribute.KeyValue{attribute.String("test.link", "retry")},
	})
	span.AddLink(trace.Link{SpanContext: a.start})

	w.WriteHeader(http.StatusOK)
	if _, err := fmt.Fprintln(w, "ok"); err != nil {
		a.logger.Error("write response", "error", err)
	}
	spanContext := span.SpanContext()
	a.logger.Info(
		"request",
		"trace_id", spanContext.TraceID().String(),
		"span_id", spanContext.SpanID().String(),
		"method", r.Method,
		"path", r.URL.Path,
		"status", http.StatusOK,
	)
}
