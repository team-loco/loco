package interceptor

import (
	"context"
	"time"

	"connectrpc.com/connect/v2"

	"github.com/team-loco/loco/gen/go/loco/audit/v1/auditv1connect"
)

type deadlineInterceptor struct {
	shutdownCtx  context.Context
	unaryTimeout time.Duration
	// extraTime is added to a procedure's unary deadline; ListAudit counts and lists, each an audit search.
	extraTime map[string]time.Duration
}

func NewDeadlineInterceptor(
	shutdownCtx context.Context, unaryTimeout, auditSearchTimeout time.Duration,
) *deadlineInterceptor {
	return &deadlineInterceptor{
		shutdownCtx:  shutdownCtx,
		unaryTimeout: unaryTimeout,
		extraTime:    map[string]time.Duration{auditv1connect.AuditServiceListAuditProcedure: 2 * auditSearchTimeout},
	}
}

func (i *deadlineInterceptor) Interceptor() connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			if spec.StreamType == connect.StreamTypeUnary {
				unaryCtx, cancel := context.WithTimeout(ctx, i.unaryTimeout+i.extraTime[spec.Procedure])
				defer cancel()
				return next(unaryCtx, spec, stream)
			}
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			stop := context.AfterFunc(i.shutdownCtx, cancel)
			defer stop()
			return next(ctx, spec, stream)
		}
	}
}
