package interceptor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestDeadlineInterceptorUnaryTimeout(t *testing.T) {
	t.Parallel()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	ctx, span := provider.Tracer("test").Start(t.Context(), "RPC request")
	ic := NewDeadlineInterceptor(t.Context(), 10*time.Millisecond)
	next := func(ctx context.Context, _ connect.Spec, _ connect.ServerStream) error {
		<-ctx.Done()
		if cause := context.Cause(ctx); !strings.Contains(cause.Error(), "RPC /test.Service/Slow exceeded 10ms") {
			t.Errorf("timeout cause = %v, want the RPC and its budget", cause)
		}
		return ctx.Err()
	}
	wrapped := ic.Interceptor()(next)
	err := wrapped(ctx, connect.Spec{StreamType: connect.StreamTypeUnary, Procedure: "/test.Service/Slow"}, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want DeadlineExceeded", err)
	}
	span.End()
	var reason string
	for _, attr := range recorder.Ended()[0].Attributes() {
		if attr.Key == "context.cause" {
			reason = attr.Value.AsString()
		}
	}
	if !strings.Contains(reason, "RPC /test.Service/Slow exceeded 10ms") {
		t.Fatalf("RPC span cancellation reason = %q, want the child context's budget", reason)
	}
}

func TestDeadlineInterceptorCancelsStreamsOnShutdown(t *testing.T) {
	t.Parallel()
	for _, streamType := range []connect.StreamType{
		connect.StreamTypeClient, connect.StreamTypeServer, connect.StreamTypeBidi,
	} {
		t.Run(streamType.String(), func(t *testing.T) {
			shutdownCtx, shutdown := context.WithCancelCause(t.Context())
			defer shutdown(nil)
			ic := NewDeadlineInterceptor(shutdownCtx, time.Second)
			started := make(chan struct{})
			next := func(ctx context.Context, _ connect.Spec, _ connect.ServerStream) error {
				close(started)
				<-ctx.Done()
				if cause := context.Cause(ctx); !strings.Contains(cause.Error(), "API shutting down: SIGTERM") {
					t.Errorf("shutdown cause = %v, want the shutdown reason", cause)
				}
				return ctx.Err()
			}
			wrapped := ic.Interceptor()(next)
			errCh := make(chan error, 1)
			go func() { errCh <- wrapped(t.Context(), connect.Spec{StreamType: streamType}, nil) }()
			<-started
			shutdown(errors.New("SIGTERM"))
			select {
			case err := <-errCh:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("err = %v, want Canceled", err)
				}
			case <-time.After(time.Second):
				t.Fatal("stream was not canceled on shutdown")
			}
		})
	}
}
