package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"connectrpc.com/connect/v2"
	"connectrpc.com/otelconnect"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	telemetryv1 "github.com/team-loco/loco/gen/go/loco/telemetry/v1"
	"github.com/team-loco/loco/gen/go/loco/telemetry/v1/telemetryv1connect"
	"github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/systemtenant"
)

const purgeFailed = "could not queue the telemetry purge"

var errPurgeScope = errors.New("purge needs a resource, workspace or organization ID, or bucket names")

// bucketUsageTables hold the object store's per-bucket usage metrics, which belong to the system
// tenant and name their bucket in Attributes['bucket'].
var bucketUsageTables = []string{"otel_metrics_gauge", "otel_metrics_sum"}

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
	"otel_storage",
}

// purgeService serves TelemetryService.Purge to the API behind purgeAuthInterceptor.
type purgeService struct {
	conn     driver.Conn
	database string
}

// NewPurgeServer serves TelemetryService.Purge on conn to the API, the only holder of a purge token. Each
// authorized call continues the API's trace.
func NewPurgeServer(gate *Gate, conn driver.Conn, database string) (*connect.Server, error) {
	tracing, err := otelconnect.NewServerInterceptor(otelconnect.WithoutMetrics(), otelconnect.WithTrustRemote())
	if err != nil {
		return nil, fmt.Errorf("purge tracing interceptor: %w", err)
	}
	server := connect.NewServer(purgeAuthInterceptor(gate), tracing)
	telemetryv1connect.RegisterTelemetryServiceHandler(server, &purgeService{conn: conn, database: database})
	return server, nil
}

// purgeAuthInterceptor refuses every call without a purge token before its body is decoded.
func purgeAuthInterceptor(gate *Gate) connect.ServerInterceptor {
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
func (s *purgeService) Purge(ctx context.Context, req *telemetryv1.PurgeRequest) (*telemetryv1.PurgeResponse, error) {
	filter, args, err := purgeFilter(req)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
	}
	for _, table := range purgeTables {
		tableFilter, tableArgs := filter, args
		if names := req.GetBuckets().GetNames(); len(names) > 0 && slices.Contains(bucketUsageTables, table) {
			tableFilter, tableArgs = bucketUsageFilter(filter, args, names)
		}
		query := fmt.Sprintf(
			"DELETE FROM %s.%s WHERE %s SETTINGS lightweight_deletes_sync = 0", s.database, table, tableFilter,
		)
		if err := clickhouse.Exec(ctx, s.conn, "DELETE "+table, query, tableArgs...); err != nil {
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
	case *telemetryv1.PurgeRequest_Buckets:
		// A bucket's gateway records name no workspace and carry the bucket's name as their resource.
		names := scope.Buckets.GetNames()
		if len(names) == 0 {
			return "", nil, errPurgeScope
		}
		return "WorkspaceId = '' AND ResourceId IN (" + placeholders(len(names)) + ")", namesArgs(names), nil
	case *telemetryv1.PurgeRequest_OrganizationId:
		if scope.OrganizationId == "" {
			return "", nil, errPurgeScope
		}
		return "OrganizationId = ?", []any{scope.OrganizationId}, nil
	}
	return "", nil, errPurgeScope
}

// bucketUsageFilter adds the buckets' usage metrics, which the system tenant holds, to filter.
func bucketUsageFilter(filter string, args []any, names []string) (string, []any) {
	gauges := "WorkspaceId = ? AND Attributes['bucket'] IN (" + placeholders(len(names)) + ")"
	return "(" + filter + ") OR (" + gauges + ")", append(
		append(slices.Clone(args), systemtenant.WorkspaceID),
		namesArgs(names)...)
}

func namesArgs(names []string) []any {
	args := make([]any, len(names))
	for i, name := range names {
		args[i] = name
	}
	return args
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

func purgeAuthError(err error) error {
	if errors.Is(err, ErrUnauthenticated) {
		return connect.NewError(connect.CodeUnauthenticated, ErrUnauthenticated.Error())
	}
	return connect.NewError(connect.CodeUnavailable, ErrAuthUnavailable.Error()).WithCause(err)
}
