package interceptor

import (
	"context"
	"fmt"
	"time"

	"connectrpc.com/connect/v2"

	"github.com/team-loco/loco/internal/otelsetup"
)

type deadlineInterceptor struct {
	shutdownCtx  context.Context
	unaryTimeout time.Duration
}

func NewDeadlineInterceptor(shutdownCtx context.Context, unaryTimeout time.Duration) *deadlineInterceptor {
	return &deadlineInterceptor{shutdownCtx: shutdownCtx, unaryTimeout: unaryTimeout}
}

func (i *deadlineInterceptor) Interceptor() connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			if spec.StreamType == connect.StreamTypeUnary {
				unaryCtx, cancel := context.WithTimeoutCause(ctx, i.unaryTimeout,
					fmt.Errorf("RPC %s exceeded %s: %w", spec.Procedure, i.unaryTimeout, context.DeadlineExceeded))
				defer cancel()
				defer otelsetup.RecordCancellationCause(unaryCtx)
				return next(unaryCtx, spec, stream)
			}
			ctx, cancel := context.WithCancelCause(ctx)
			defer cancel(fmt.Errorf("RPC stream handler completed: %w", context.Canceled))
			stop := context.AfterFunc(i.shutdownCtx, func() {
				cancel(fmt.Errorf("API shutting down: %w: %w", context.Cause(i.shutdownCtx), context.Canceled))
			})
			defer stop()
			defer otelsetup.RecordCancellationCause(ctx)
			return next(ctx, spec, stream)
		}
	}
}
