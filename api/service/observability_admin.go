package service

import (
	"context"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	"github.com/team-loco/loco/gen/go/loco/admin/v1/adminv1connect"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/systemtenant"
)

// ObservabilityAdminServer fixes the reader to installation telemetry at registration.
// Public requests have no field that can switch to this scope.
type ObservabilityAdminServer struct{ reader *ObservabilityServer }

func NewObservabilityAdminServer(reader *ObservabilityServer) *ObservabilityAdminServer {
	platform := *reader
	platform.platform = true
	return &ObservabilityAdminServer{reader: &platform}
}

// systemScope is the scope every installation read runs in.
func systemScope() *observabilityv1.Scope {
	return &observabilityv1.Scope{WorkspaceId: systemtenant.WorkspaceID}
}

func (s *ObservabilityAdminServer) QueryLogs(
	ctx context.Context,
	req *adminv1.QueryLogsRequest,
) (*observabilityv1.QueryLogsResponse, error) {
	return s.reader.QueryLogs(ctx, &observabilityv1.QueryLogsRequest{Scope: systemScope(), Params: req.GetParams()})
}

func (s *ObservabilityAdminServer) QueryLogBuckets(
	ctx context.Context,
	req *adminv1.QueryLogBucketsRequest,
) (*observabilityv1.QueryLogBucketsResponse, error) {
	return s.reader.QueryLogBuckets(
		ctx, &observabilityv1.QueryLogBucketsRequest{Scope: systemScope(), Params: req.GetParams()},
	)
}

func (s *ObservabilityAdminServer) QueryMetrics(
	ctx context.Context,
	req *adminv1.QueryMetricsRequest,
) (*observabilityv1.QueryMetricsResponse, error) {
	return s.reader.queryMetrics(
		ctx,
		&observabilityv1.QueryMetricsRequest{Scope: systemScope(), Params: req.GetParams()},
		chClient.MetricsQuery{GroupBy: req.GetGroupBy(), TopGroups: req.GetTopGroups()},
	)
}

func (s *ObservabilityAdminServer) ListTraces(
	ctx context.Context,
	req *adminv1.ListTracesRequest,
) (*observabilityv1.ListTracesResponse, error) {
	return s.reader.ListTraces(ctx, &observabilityv1.ListTracesRequest{Scope: systemScope(), Params: req.GetParams()})
}

func (s *ObservabilityAdminServer) QueryTraceBuckets(
	ctx context.Context,
	req *adminv1.QueryTraceBucketsRequest,
) (*observabilityv1.QueryTraceBucketsResponse, error) {
	return s.reader.QueryTraceBuckets(
		ctx, &observabilityv1.QueryTraceBucketsRequest{Scope: systemScope(), Params: req.GetParams()},
	)
}

func (s *ObservabilityAdminServer) GetTrace(
	ctx context.Context,
	req *adminv1.GetTraceRequest,
) (*observabilityv1.GetTraceResponse, error) {
	return s.reader.GetTrace(ctx, &observabilityv1.GetTraceRequest{Scope: systemScope(), Params: req.GetParams()})
}

func (s *ObservabilityAdminServer) TailLogs(
	ctx context.Context,
	req *adminv1.TailLogsRequest,
	stream adminv1connect.ObservabilityAdminServiceTailLogsServerStream,
) error {
	return s.reader.tailLogs(
		ctx,
		&observabilityv1.TailLogsRequest{Scope: systemScope(), Params: req.GetParams()},
		stream.SendHeaders,
		stream.Send,
	)
}
