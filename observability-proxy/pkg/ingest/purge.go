package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"connectrpc.com/connect/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	telemetryv1 "github.com/team-loco/loco/gen/go/loco/telemetry/v1"
)

const purgeFailed = "could not queue the telemetry purge"

var errPurgeScope = errors.New("purge needs a resource, workspace or organization ID")

// purgeTables is every table the ClickHouse migrations create that holds tenant telemetry.
var purgeTables = []string{
	"otel_logs",
	"otel_traces",
	"otel_traces_trace_id_ts",
	"otel_metrics_gauge",
	"otel_metrics_sum",
	"otel_metrics_histogram",
	"otel_metrics_exponential_histogram",
	"otel_metrics_summary",
}

// PurgeService serves TelemetryService.Purge to the API behind PurgeAuthInterceptor.
type PurgeService struct {
	conn     driver.Conn
	database string
}

func NewPurgeService(conn driver.Conn, database string) *PurgeService {
	return &PurgeService{conn: conn, database: database}
}

// PurgeAuthInterceptor refuses every call without a purge token before its body is decoded.
func PurgeAuthInterceptor(gate *Gate) connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			info, _ := connect.CallInfoForServerContext(ctx)
			if err := gate.AuthorizePurge(ctx, info.RequestHeader().Get(authorizationHeader)); err != nil {
				return purgeAuthError(err)
			}
			return next(ctx, spec, stream)
		}
	}
}

// Purge queues a lightweight delete of the scope's rows on every telemetry table. ClickHouse
// returns once each delete is queued and removes the rows in the background.
func (s *PurgeService) Purge(ctx context.Context, req *telemetryv1.PurgeRequest) (*telemetryv1.PurgeResponse, error) {
	filter, args, err := purgeFilter(req)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
	}
	for _, table := range purgeTables {
		query := fmt.Sprintf(
			"DELETE FROM %s.%s WHERE %s SETTINGS lightweight_deletes_sync = 0", s.database, table, filter,
		)
		if err := s.conn.Exec(ctx, query, args...); err != nil {
			return nil, connect.NewError(connect.CodeUnavailable, purgeFailed).
				WithCause(fmt.Errorf("%s: %w", table, err))
		}
	}
	slog.InfoContext(ctx, "queued telemetry purge", "filter", filter, "ids", args, "tables", purgeTables)
	return &telemetryv1.PurgeResponse{}, nil
}

// purgeFilter refuses empty IDs, which would match the cluster-level rows that name no tenant.
func purgeFilter(req *telemetryv1.PurgeRequest) (string, []any, error) {
	switch scope := req.GetScope().(type) {
	case *telemetryv1.PurgeRequest_Resource:
		workspaceID, resourceID := scope.Resource.GetWorkspaceId(), scope.Resource.GetResourceId()
		if workspaceID == "" || resourceID == "" {
			return "", nil, errPurgeScope
		}
		return "WorkspaceId = ? AND ResourceId = ?", []any{workspaceID, resourceID}, nil
	case *telemetryv1.PurgeRequest_WorkspaceId:
		if scope.WorkspaceId == "" {
			return "", nil, errPurgeScope
		}
		return "WorkspaceId = ?", []any{scope.WorkspaceId}, nil
	case *telemetryv1.PurgeRequest_OrganizationId:
		if scope.OrganizationId == "" {
			return "", nil, errPurgeScope
		}
		return "OrganizationId = ?", []any{scope.OrganizationId}, nil
	}
	return "", nil, errPurgeScope
}

func purgeAuthError(err error) error {
	if errors.Is(err, ErrUnauthenticated) {
		return connect.NewError(connect.CodeUnauthenticated, ErrUnauthenticated.Error())
	}
	return connect.NewError(connect.CodeUnavailable, ErrAuthUnavailable.Error()).WithCause(err)
}
