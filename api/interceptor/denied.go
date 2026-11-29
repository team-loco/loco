package interceptor

import (
	"context"
	"log/slog"

	"connectrpc.com/connect/v2"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/audit"
)

// NewDeniedInterceptor writes a denied audit record when authorization refuses a state-changing
// RPC. It runs inside the auth interceptor, after the handler's own transaction has ended.
func NewDeniedInterceptor(pool *pgxpool.Pool) connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			watched, denial := audit.WithDenial(ctx)
			err := next(watched, spec, stream)
			if err == nil {
				return nil
			}
			if recordErr := audit.RecordDenied(ctx, pool, denial, err); recordErr != nil {
				slog.ErrorContext(ctx, "denied request not recorded", "procedure", spec.Procedure, "error", recordErr)
			}
			return err
		}
	}
}
