package service

import (
	"context"
	"fmt"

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

func (s *ObservabilityAdminServer) QueryLogs(
	ctx context.Context,
	req *adminv1.QueryLogsRequest,
) (*adminv1.QueryLogsResponse, error) {
	input := &observabilityv1.QueryLogsRequest{
		WorkspaceId:       systemtenant.WorkspaceID,
		StartTime:         req.GetStartTime(),
		EndTime:           req.GetEndTime(),
		Query:             req.GetQuery(),
		PageSize:          req.GetPageSize(),
		PageToken:         req.GetPageToken(),
		Order:             req.GetOrder(),
		IncludeTotalCount: req.GetIncludeTotalCount(),
	}
	response, err := s.reader.QueryLogs(ctx, input)
	if err != nil {
		return nil, err
	}
	return &adminv1.QueryLogsResponse{
		Entries:       response.GetEntries(),
		NextPageToken: response.GetNextPageToken(),
		TotalCount:    response.GetTotalCount(),
	}, nil
}

func (s *ObservabilityAdminServer) QueryLogBuckets(
	ctx context.Context,
	req *adminv1.QueryLogBucketsRequest,
) (*adminv1.QueryLogBucketsResponse, error) {
	input := &observabilityv1.QueryLogBucketsRequest{
		WorkspaceId:     systemtenant.WorkspaceID,
		StartTime:       req.GetStartTime(),
		EndTime:         req.GetEndTime(),
		Query:           req.GetQuery(),
		IntervalSeconds: req.GetIntervalSeconds(),
		GroupBy:         req.GetGroupBy(),
	}
	response, err := s.reader.QueryLogBuckets(ctx, input)
	if err != nil {
		return nil, err
	}
	return &adminv1.QueryLogBucketsResponse{
		Buckets: response.GetBuckets(),
	}, nil
}

func (s *ObservabilityAdminServer) QueryMetrics(
	ctx context.Context,
	req *adminv1.QueryMetricsRequest,
) (*adminv1.QueryMetricsResponse, error) {
	input := &observabilityv1.QueryMetricsRequest{
		WorkspaceId:      systemtenant.WorkspaceID,
		StartTime:        req.GetStartTime(),
		EndTime:          req.GetEndTime(),
		MetricName:       req.GetMetricName(),
		IntervalSeconds:  req.GetIntervalSeconds(),
		Aggregation:      req.GetAggregation(),
		Region:           req.GetRegion(),
		Attributes:       req.GetAttributes(),
		CombineResources: req.GetCombineResources(),
		SumPods:          req.GetSumPods(),
		ByRegion:         req.GetByRegion(),
		Regions:          req.GetRegions(),
		AttributeIn:      req.GetAttributeIn(),
	}
	response, err := s.reader.queryMetrics(
		ctx,
		&chClient.MetricsQuery{QueryMetricsRequest: input, GroupBy: req.GetGroupBy(), TopGroups: req.GetTopGroups()},
	)
	if err != nil {
		return nil, err
	}
	return &adminv1.QueryMetricsResponse{
		Series: response.GetSeries(),
	}, nil
}

func (s *ObservabilityAdminServer) ListTraces(
	ctx context.Context,
	req *adminv1.ListTracesRequest,
) (*adminv1.ListTracesResponse, error) {
	input := &observabilityv1.ListTracesRequest{
		Scope: &observabilityv1.TraceScope{
			WorkspaceId: systemtenant.WorkspaceID,
			TraceIds:    req.GetTraceIds(),
		},
		StartTime:            req.GetStartTime(),
		EndTime:              req.GetEndTime(),
		Query:                req.GetQuery(),
		PageSize:             req.GetPageSize(),
		PageToken:            req.GetPageToken(),
		OrderBy:              req.GetOrderBy(),
		Descending:           req.GetDescending(),
		IncludeTotalCount:    req.GetIncludeTotalCount(),
		AttributeKeys:        req.GetAttributeKeys(),
		IncludeAttributeKeys: req.GetIncludeAttributeKeys(),
	}
	response, err := s.reader.ListTraces(ctx, input)
	if err != nil {
		return nil, err
	}
	return &adminv1.ListTracesResponse{
		Summaries:     response.GetSummaries(),
		TotalCount:    response.GetTotalCount(),
		NextPageToken: response.GetNextPageToken(),
	}, nil
}

func (s *ObservabilityAdminServer) QueryTraceBuckets(
	ctx context.Context,
	req *adminv1.QueryTraceBucketsRequest,
) (*adminv1.QueryTraceBucketsResponse, error) {
	input := &observabilityv1.QueryTraceBucketsRequest{
		Scope:           &observabilityv1.TraceScope{WorkspaceId: systemtenant.WorkspaceID},
		StartTime:       req.GetStartTime(),
		EndTime:         req.GetEndTime(),
		Query:           req.GetQuery(),
		IntervalSeconds: req.GetIntervalSeconds(),
	}
	response, err := s.reader.QueryTraceBuckets(ctx, input)
	if err != nil {
		return nil, err
	}
	return &adminv1.QueryTraceBucketsResponse{
		Buckets: response.GetBuckets(),
		Total:   response.GetTotal(),
	}, nil
}

func (s *ObservabilityAdminServer) GetTrace(
	ctx context.Context,
	req *adminv1.GetTraceRequest,
) (*adminv1.GetTraceResponse, error) {
	input := &observabilityv1.GetTraceRequest{
		Scope:   &observabilityv1.TraceScope{WorkspaceId: systemtenant.WorkspaceID},
		TraceId: req.GetTraceId(),
	}
	response, err := s.reader.GetTrace(ctx, input)
	if err != nil {
		return nil, err
	}
	return &adminv1.GetTraceResponse{
		Spans:               response.GetSpans(),
		LinkedFrom:          response.GetLinkedFrom(),
		LinkedFromTruncated: response.GetLinkedFromTruncated(),
	}, nil
}

func (s *ObservabilityAdminServer) TailLogs(
	ctx context.Context,
	req *adminv1.TailLogsRequest,
	stream adminv1connect.ObservabilityAdminServiceTailLogsServerStream,
) error {
	input := &observabilityv1.TailLogsRequest{
		WorkspaceId: systemtenant.WorkspaceID,
		Query:       req.GetQuery(),
		StartTime:   req.GetStartTime(),
	}
	return s.reader.tailLogs(ctx, input, stream.SendHeaders, func(response *observabilityv1.TailLogsResponse) error {
		switch event := response.GetEvent().(type) {
		case *observabilityv1.TailLogsResponse_Entry:
			return stream.Send(&adminv1.TailLogsResponse{Event: &adminv1.TailLogsResponse_Entry{Entry: event.Entry}})
		case *observabilityv1.TailLogsResponse_Heartbeat:
			return stream.Send(
				&adminv1.TailLogsResponse{Event: &adminv1.TailLogsResponse_Heartbeat{Heartbeat: event.Heartbeat}},
			)
		default:
			return fmt.Errorf("unknown log tail event %T", event)
		}
	})
}
