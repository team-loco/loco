package interceptor

import (
	"context"
	"errors"
	"io"
	"log/slog"

	"connectrpc.com/connect/v2"

	"github.com/team-loco/loco/internal/clickhouse/clickhouseerr"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	publicRequestFailed        = "request failed"
	publicRequestCanceled      = "request canceled"
	publicDeadlineExceeded     = "request deadline exceeded"
	publicTelemetryMemoryLimit = "Telemetry storage has reached a memory limit. " +
		"Logs, metrics and traces may be unavailable."
)

func NewErrorInterceptor() connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			err := next(ctx, spec, stream)
			if err == nil {
				return nil
			}
			// Only an error the handler built itself is public. One found deeper in the chain, such
			// as an outbound RPC's, carries another server's message.
			if connectErr, ok := err.(*connect.Error); ok { //nolint:errorlint // see above
				return connectErr
			}
			if public, ok := rpcerr.Public(err); ok {
				return public
			}
			if errors.Is(err, io.EOF) {
				return err
			}
			// A cancellation under a live request comes from a dependency, such as a closing pool, and is internal.
			if errors.Is(err, context.Canceled) && ctx.Err() != nil {
				return connect.NewError(connect.CodeCanceled, publicRequestCanceled).WithCause(err)
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return connect.NewError(connect.CodeDeadlineExceeded, publicDeadlineExceeded).WithCause(err)
			}
			slog.ErrorContext(ctx, "handler failed", "procedure", spec.Procedure, "error", err)
			if clickhouseerr.MemoryLimitExceeded(err) {
				return connect.NewError(connect.CodeUnavailable, publicTelemetryMemoryLimit).WithCause(err)
			}
			return connect.NewError(connect.CodeInternal, publicRequestFailed).WithCause(err)
		}
	}
}
