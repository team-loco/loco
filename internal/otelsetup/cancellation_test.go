package otelsetup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

const exceptionMessageKey = "exception.message"

func TestStartRecordsKnownCancellationCauses(t *testing.T) {
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", collector.URL)
	previous, propagator := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		otel.SetTextMapPropagator(propagator)
	})
	provider, err := Start(t.Context(), testServiceName, testVersion)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := Stop(provider); err != nil {
			t.Error(err)
		}
	}()
	recorder := tracetest.NewSpanRecorder()
	provider.RegisterSpanProcessor(recorder)
	cause := errors.New("sync stream replaced by a new connection")
	ctx, cancel := context.WithCancelCause(t.Context())
	ctx, span := otel.Tracer("cancellation-test").Start(ctx, "apply report")
	_, child := span.TracerProvider().Tracer("dependency").Start(ctx, "database")
	cancel(cause)
	child.RecordError(ctx.Err())
	child.SetStatus(codes.Error, ctx.Err().Error())
	child.End()
	span.RecordError(ctx.Err())
	span.SetStatus(codes.Error, ctx.Err().Error())
	span.End()
	ended := recorder.Ended()
	if len(ended) != 2 {
		t.Fatalf("ended %d spans, want 2", len(ended))
	}
	if got := ended[0].Status(); got.Code != codes.Error || !strings.Contains(got.Description, cause.Error()) {
		t.Errorf("status = %+v, want the cancellation reason", got)
	}
	var message string
	for _, event := range ended[0].Events() {
		for _, attr := range event.Attributes {
			if attr.Key == exceptionMessageKey {
				message = attr.Value.AsString()
			}
		}
	}
	if !strings.Contains(message, cause.Error()) {
		t.Errorf("exception.message = %q, want the cancellation reason", message)
	}
}

func TestCancellationTracingPreservesErrorSemantics(t *testing.T) {
	cause := errors.New("background worker stopped")
	for _, test := range []struct {
		name     string
		known    bool
		deadline bool
		failure  error
		status   codes.Code
		want     string
	}{
		{name: "unknown cancellation", failure: context.Canceled, status: codes.Error, want: "context canceled"},
		{
			name: "wrapped cancellation", known: true,
			failure: fmt.Errorf("read database: %w", context.Canceled), status: codes.Error,
			want: "read database: context canceled: background worker stopped",
		},
		{
			name: "deadline", known: true, deadline: true,
			failure: context.DeadlineExceeded, status: codes.Error,
			want: "context deadline exceeded: background worker stopped",
		},
		{
			name: "unrelated error", known: true,
			failure: errors.New("database unavailable"), status: codes.Error, want: "database unavailable",
		},
		{name: "successful cleanup", known: true, status: codes.Unset},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			ctx := t.Context()
			var cancel func()
			if test.deadline {
				ctx, cancel = context.WithDeadlineCause(ctx, time.Now().Add(-time.Second), cause)
			} else {
				var stop context.CancelCauseFunc
				ctx, stop = context.WithCancelCause(ctx)
				cancel = func() { stop(nil) }
				if test.known {
					stop(cause)
				} else {
					stop(nil)
				}
			}
			defer cancel()
			_, span := (cancellationProvider{provider}).Tracer("test").Start(ctx, test.name)
			span.RecordError(test.failure)
			if test.failure != nil {
				span.SetStatus(test.status, test.failure.Error())
			}
			span.End()
			ended := recorder.Ended()[0]
			if ended.Status().Code != test.status {
				t.Errorf("status = %+v, want %s", ended.Status(), test.status)
			}
			if test.failure == nil {
				if len(ended.Events()) != 0 {
					t.Fatal("clean cancellation recorded an exception")
				}
				return
			}
			var message string
			for _, attr := range ended.Events()[0].Attributes {
				if attr.Key == exceptionMessageKey {
					message = attr.Value.AsString()
				}
			}
			if message != test.want {
				t.Errorf("exception = %q, want %q", message, test.want)
			}
		})
	}
}

func TestHTTPRequestCancellationNamesTheOrigin(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := cancellationProvider{sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))}
	started, ended := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ctx := WithHTTPRequestContext(r.Context())
		ctx, span := provider.Tracer("test").Start(ctx, "database query")
		close(started)
		<-ctx.Done()
		span.RecordError(ctx.Err())
		span.SetStatus(codes.Error, ctx.Err().Error())
		span.End()
		close(ended)
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		response, requestErr := server.Client().Do(req)
		if response != nil {
			requestErr = errors.Join(requestErr, response.Body.Close())
		}
		result <- requestErr
	}()
	select {
	case <-started:
	case err := <-result:
		t.Fatalf("request ended before the handler started: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach the handler")
	}
	cancel()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the HTTP request did not cancel its work")
	}
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("HTTP error = %v, want cancellation", err)
	}
	if status := recorder.Ended()[0].Status(); !strings.Contains(status.Description, "HTTP request ended") {
		t.Fatalf("span status = %+v, want the HTTP request origin", status)
	}
}

func TestChildCancellationIsNotAttributedToALiveHTTPRequest(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := cancellationProvider{sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))}
	ctx, cancel := context.WithCancel(WithHTTPRequestContext(t.Context()))
	ctx, span := provider.Tracer("test").Start(ctx, "independent child")
	cancel()
	span.SetStatus(codes.Error, ctx.Err().Error())
	span.End()
	if status := recorder.Ended()[0].Status(); status.Description != context.Canceled.Error() {
		t.Fatalf("child cancellation = %+v, want no invented request cancellation", status)
	}
}

func TestCancellationTracingPreservesPanicRecording(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := cancellationProvider{sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))}
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_, span := provider.Tracer("test").Start(t.Context(), "panicking handler")
		defer span.End(trace.WithStackTrace(true))
		panic("handler panic")
	}()
	if recovered != "handler panic" {
		t.Fatalf("recovered = %v, want the original panic", recovered)
	}
	ended := recorder.Ended()
	if len(ended) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(ended))
	}
	var message, stack string
	for _, event := range ended[0].Events() {
		for _, attr := range event.Attributes {
			switch attr.Key {
			case exceptionMessageKey:
				message = attr.Value.AsString()
			case "exception.stacktrace":
				stack = attr.Value.AsString()
			}
		}
	}
	if message != "handler panic" || stack == "" {
		t.Fatalf("panic exception = %q, stack = %q, want the panic and stack", message, stack)
	}
}
