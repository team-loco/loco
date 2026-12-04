package otelsetup

import (
	"context"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// Instrumentation often records ctx.Err(), which omits the reason supplied to CancelCauseFunc.
// Keep that reason in spans without changing the errors returned to callers.
type cancellationProvider struct {
	trace.TracerProvider
}

func (p cancellationProvider) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	return cancellationTracer{Tracer: p.TracerProvider.Tracer(name, opts...)}
}

type cancellationTracer struct {
	trace.Tracer
}

//nolint:spancheck // The caller ends the returned span wrapper.
func (t cancellationTracer) Start(
	ctx context.Context, name string, opts ...trace.SpanStartOption,
) (context.Context, trace.Span) {
	ctx, span := t.Tracer.Start(ctx, name, opts...)
	wrapped := cancellationSpan{Span: span, ctx: ctx}
	return trace.ContextWithSpan(ctx, wrapped), wrapped
}

type cancellationSpan struct {
	trace.Span
	ctx context.Context
}

func (s cancellationSpan) RecordError(err error, opts ...trace.EventOption) {
	if err != nil && errors.Is(err, s.ctx.Err()) {
		if cause := cancellationCause(s.ctx); cause != nil && !errors.Is(err, cause) {
			err = fmt.Errorf("%w: %w", err, cause)
		}
	}
	s.Span.RecordError(err, opts...)
}

func (s cancellationSpan) SetStatus(code codes.Code, description string) {
	if err := s.ctx.Err(); err != nil && code == codes.Error {
		if cause := cancellationCause(s.ctx); cause != nil && description == err.Error() {
			description = cause.Error()
		}
	}
	s.Span.SetStatus(code, description)
}

func (s cancellationSpan) End(opts ...trace.SpanEndOption) {
	defer s.Span.End(opts...)
	RecordCancellationCause(s.ctx)
	// Re-panic through the deferred SDK End so its panic recording remains effective.
	if recovered := recover(); recovered != nil {
		panic(recovered)
	}
}

func cancellationCause(ctx context.Context) error {
	err := ctx.Err()
	cause := context.Cause(ctx)
	if cause != err { //nolint:errorlint // Wrapped sentinels carry a reason; generic ones do not.
		return cause
	}
	if err == nil {
		return nil
	}
	request, ok := ctx.Value(httpRequestContextKey{}).(context.Context)
	if ok && request.Err() != nil {
		return fmt.Errorf("HTTP request ended: %w", err)
	}
	return nil
}

// RecordCancellationCause attaches a known cancellation reason to the current span.
// Request middleware uses it when the span predates the context owning the timeout or shutdown.
func RecordCancellationCause(ctx context.Context) {
	if cause := cancellationCause(ctx); cause != nil {
		trace.SpanFromContext(ctx).SetAttributes(attribute.String("context.cause", cause.Error()))
	}
}

func (s cancellationSpan) TracerProvider() trace.TracerProvider {
	return cancellationProvider{TracerProvider: s.Span.TracerProvider()}
}

type httpRequestContextKey struct{}

// WithHTTPRequestContext identifies the incoming request whose lifetime bounds the work.
// Checking the original context keeps an independent child cancellation from being blamed on the client.
func WithHTTPRequestContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, httpRequestContextKey{}, ctx)
}
