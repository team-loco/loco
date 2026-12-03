package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/api/reqctx"
	"github.com/team-loco/loco/internal/otelsetup"
)

const streamRecheckSpan = "stream.recheck"

var errStreamValidation = errors.New("stream credential validation is not configured")

// StreamConfig bounds how long an open stream can retain outdated access.
type StreamConfig struct {
	Interval time.Duration
	Timeout  time.Duration
}

type streamValidation struct {
	config StreamConfig
	read   func(context.Context) (reqctx.Principal, error)
}

type streamValidationKey struct{}

// WithStreamValidation supplies the authenticated credential's read-only validator.
func WithStreamValidation(
	ctx context.Context,
	config StreamConfig,
	read func(context.Context) (reqctx.Principal, error),
) context.Context {
	return context.WithValue(ctx, streamValidationKey{}, streamValidation{config: config, read: read})
}

// GuardStream rechecks the original credential and the stream's target permissions,
// including while no data is sent. Stop joins the validator and returns its failure.
func GuardStream(
	ctx context.Context,
	authorize func(context.Context) error,
) (context.Context, func() error, error) {
	validation, ok := ctx.Value(streamValidationKey{}).(streamValidation)
	if !ok || validation.read == nil || validation.config.Interval <= 0 || validation.config.Timeout <= 0 {
		return nil, nil, errStreamValidation
	}
	var spanOpts []trace.SpanStartOption
	if info, ok := connect.CallInfoForServerContext(ctx); ok {
		spanOpts = append(spanOpts, trace.WithAttributes(semconv.RPCMethod(strings.TrimLeft(info.Spec.Procedure, "/"))))
	}
	check := func(ctx context.Context) (err error) {
		stream := ctx
		ctx, span := tracing.StartLinked(ctx, streamRecheckSpan, spanOpts...)
		defer func() { tracing.EndLive(stream, span, err) }()
		ctx, cancel := context.WithTimeoutCause(
			ctx,
			validation.config.Timeout,
			fmt.Errorf(
				"stream credential validation exceeded %s: %w",
				validation.config.Timeout,
				context.DeadlineExceeded,
			),
		)
		defer cancel()
		defer otelsetup.RecordCancellationCause(ctx)
		principal, err := validation.read(ctx)
		if err == nil {
			err = authorize(reqctx.WithPrincipal(ctx, principal))
		}
		// Deleting a credential also removes its grants, so a denial can mean the credential is gone.
		if connect.CodeOf(err) == connect.CodePermissionDenied {
			if _, readErr := validation.read(ctx); readErr != nil {
				err = readErr
			}
		}
		return err
	}
	if err := check(ctx); err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	done := make(chan struct{})
	var failure error
	go func() {
		ticker := time.NewTicker(validation.config.Interval)
		defer close(done)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := check(ctx); err != nil {
					if ctx.Err() != nil {
						return
					}
					cancel(err)
					failure = err
					if abort, ok := ctx.Value(streamAbortKey{}).(func(time.Duration)); ok {
						abort(validation.config.Timeout)
					}
					return
				}
			}
		}
	}()
	stop := func() error {
		cancel(fmt.Errorf("stream handler completed; credential monitoring stopped: %w", context.Canceled))
		otelsetup.RecordCancellationCause(ctx)
		<-done
		return failure
	}
	return ctx, stop, nil
}
