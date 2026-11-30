package ingest

import (
	"context"
	"errors"
	"fmt"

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

// PurgeService serves TelemetryService.Purge to the API.
type PurgeService struct {
	gate     *Gate
	conn     driver.Conn
	database string
}

func NewPurgeService(gate *Gate, conn driver.Conn, database string) *PurgeService {
	return &PurgeService{gate: gate, conn: conn, database: database}
}

// Purge queues a lightweight delete of the scope's rows on every telemetry table. ClickHouse
// returns once each delete is queued and removes the rows in the background.
func (s *PurgeService) Purge(ctx context.Context, req *telemetryv1.PurgeRequest) (*telemetryv1.PurgeResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	if err := s.gate.AuthorizePurge(ctx, info.RequestHeader().Get(authorizationHeader)); err != nil {
		return nil, purgeAuthError(err)
	}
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
