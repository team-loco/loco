package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/guardrails"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/gen/go/loco/observability/v1/observabilityv1connect"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/logquery"
	"github.com/team-loco/loco/internal/rpcerr"
	"github.com/team-loco/loco/internal/systemtenant"
)

// maxResourceReadChecks bounds the permission checks one request naming resources can cause.
const maxResourceReadChecks = 100

const publicPathBreakdownTooBroad = "Path breakdown is too broad. Shorten the time range or filter paths."

// workspaceOnlyLogFields are the log query fields the installation scope rejects.
var workspaceOnlyLogFields = []string{chClient.ResourceField, chClient.BuildField, chClient.RunField}

var errObservabilityUnavailable = errors.New("observability is unavailable")

var _ observabilityv1connect.ObservabilityServiceHandler = (*ObservabilityServer)(nil)

// ObservabilityConfig bounds the logs, metrics and traces one request can read.
type ObservabilityConfig struct {
	Limits               guardrails.Limits
	MaxTailDuration      time.Duration
	RequestMetricsLimits chClient.RequestMetricsLimits
	// CountLimits holds the install's retention limits, which cap each workspace's retention.
	CountLimits *configv1.CountLimits
	// SystemRetentionDays is how many days the installation scope keeps each signal.
	SystemRetentionDays int32
}

// ObservabilityServer reads the telemetry the observability proxy writes to ClickHouse.
type ObservabilityServer struct {
	// clickhouse is nil when the installation has no ClickHouse; every call is then Unavailable.
	clickhouse *chClient.Client
	authz      *authz.Authorizer
	queries    *genDb.Queries
	cfg        ObservabilityConfig
	platform   bool
}

func NewObservabilityServer(
	clickhouse *chClient.Client,
	authorizer *authz.Authorizer,
	queries *genDb.Queries,
	cfg ObservabilityConfig,
) *ObservabilityServer {
	return &ObservabilityServer{clickhouse: clickhouse, authz: authorizer, queries: queries, cfg: cfg}
}

func (s *ObservabilityServer) QueryLogs(
	ctx context.Context,
	req *observabilityv1.QueryLogsRequest,
) (*observabilityv1.QueryLogsResponse, error) {
	if err := guardrails.ValidateLogsRequest(req); err != nil {
		return nil, rpcerr.New(connect.CodeInvalidArgument, err)
	}
	params := req.GetParams()
	query, err := s.logQuery(ctx, req.GetScope(), params.GetQuery())
	if err != nil {
		return nil, err
	}
	query.Start, query.End = params.GetStartTime().AsTime(), params.GetEndTime().AsTime()
	query.Start, err = s.keptStart(ctx, req.GetScope().GetWorkspaceId(), s.platform, logRetention, query.Start)
	if err != nil {
		return nil, err
	}
	if query.Start.After(query.End) {
		return &observabilityv1.QueryLogsResponse{}, nil
	}
	query.Limit = guardrails.ClampLimit(params.GetPageSize(), s.cfg.Limits)
	query.Cursor, query.Order, query.CountMatches = params.GetPageToken(), params.GetOrder(), params.GetIncludeTotalCount()
	response, err := s.clickhouse.QueryLogs(ctx, query)
	if errors.Is(err, chClient.ErrInvalidLogCursor) {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidRequest).WithCause(err)
	}
	if err != nil {
		return nil, fmt.Errorf("query logs: %w", err)
	}
	return response, nil
}

func (s *ObservabilityServer) QueryLogBuckets(
	ctx context.Context,
	req *observabilityv1.QueryLogBucketsRequest,
) (*observabilityv1.QueryLogBucketsResponse, error) {
	if err := guardrails.ValidateLogBucketsRequest(req, s.cfg.Limits); err != nil {
		return nil, rpcerr.New(connect.CodeInvalidArgument, err)
	}
	params := req.GetParams()
	query, err := s.logQuery(ctx, req.GetScope(), params.GetQuery())
	if err != nil {
		return nil, err
	}
	query.Start, query.End = params.GetStartTime().AsTime(), params.GetEndTime().AsTime()
	query.Start, err = s.keptStart(ctx, req.GetScope().GetWorkspaceId(), s.platform, logRetention, query.Start)
	if err != nil {
		return nil, err
	}
	if query.Start.After(query.End) {
		return &observabilityv1.QueryLogBucketsResponse{}, nil
	}
	response, err := s.clickhouse.QueryLogBuckets(ctx, query, params.GetIntervalSeconds(), params.GetGroupBy())
	if err != nil {
		return nil, fmt.Errorf("query log buckets: %w", err)
	}
	return response, nil
}

// logQuery parses text, authorizes the caller and returns the scope and filter to read.
func (s *ObservabilityServer) logQuery(
	ctx context.Context,
	scope *observabilityv1.Scope,
	text string,
) (chClient.LogQuery, error) {
	filter, resources, err := s.parseQuery(ctx, text, chClient.ValidateLogFilter, scope)
	if err != nil {
		return chClient.LogQuery{}, err
	}
	query := chClient.LogQuery{
		WorkspaceID:   queryWorkspace(scope.GetWorkspaceId(), s.platform),
		EnvironmentID: scope.GetEnvironmentId(),
		ResourceIDs:   scope.GetResourceIds(),
		Filter:        filter,
		Names:         chClient.LogNames{Resources: resources},
	}
	if s.platform {
		return query, nil
	}
	buckets, err := s.environmentBuckets(ctx, scope.GetWorkspaceId(), scope.GetEnvironmentId(), scope.GetResourceIds())
	if err != nil {
		return chClient.LogQuery{}, err
	}
	query.BucketNames = bucketNamesByResource(buckets)
	query.Names.Resources = withBucketNames(resources, query.BucketNames)
	return query, nil
}

// withBucketNames gives each bucket among resources the S3 names its rows carry as their resource,
// which the resource field must match.
func withBucketNames(resources []chClient.ResourceName, bucketNames map[string][]string) []chClient.ResourceName {
	named := make([]chClient.ResourceName, 0, len(resources))
	for _, resource := range resources {
		names, bucket := bucketNames[resource.ID]
		if !bucket {
			named = append(named, resource)
		}
		for _, name := range names {
			named = append(named, chClient.ResourceName{ID: name, Name: resource.Name})
		}
	}
	return named
}

// parseQuery parses text and checks it with validate, authorizes the caller to read the scope and
// returns the query with the resource names it needs.
func (s *ObservabilityServer) parseQuery(
	ctx context.Context,
	text string,
	validate func(logquery.Expr) error,
	scope *observabilityv1.Scope,
) (logquery.Expr, []chClient.ResourceName, error) {
	query, err := parseFilter(text, validate)
	if err != nil {
		return nil, nil, err
	}
	if err = s.authorizeRead(ctx, scope); err != nil {
		return nil, nil, err
	}
	return s.resolveFilter(ctx, query, scope.GetWorkspaceId())
}

// parseFilter parses text and checks it with validate.
func parseFilter(text string, validate func(logquery.Expr) error) (logquery.Expr, error) {
	query, err := logquery.Parse(text)
	if err == nil {
		err = validate(query)
	}
	if err != nil {
		return nil, querySyntaxError(err)
	}
	return query, nil
}

// resolveFilter returns the query with the workspace's resource names when it has a resource field.
// The system scope has no resources: it takes component, cluster and node instead. The caller is
// already authorized to read the scope.
func (s *ObservabilityServer) resolveFilter(
	ctx context.Context,
	query logquery.Expr,
	workspaceID string,
) (logquery.Expr, []chClient.ResourceName, error) {
	if s.platform {
		system, err := systemQuery(query)
		if err != nil {
			return nil, nil, querySyntaxError(err)
		}
		return system, nil, nil
	}
	if !logquery.Uses(query, chClient.ResourceField) {
		return query, nil, nil
	}
	resources, err := s.resourceNames(ctx, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	return query, resources, nil
}

func (s *ObservabilityServer) resourceNames(ctx context.Context, workspaceID string) ([]chClient.ResourceName, error) {
	workspace, err := parseID("workspace_id", workspaceID)
	if err != nil {
		return nil, err
	}
	rows, err := s.queries.ListWorkspaceResourceSlugs(ctx, workspace)
	if err != nil {
		return nil, fmt.Errorf("list resource names: %w", err)
	}
	names := make([]chClient.ResourceName, len(rows))
	for i, row := range rows {
		names[i] = chClient.ResourceName{ID: row.ID.String(), Name: row.Slug}
	}
	return names, nil
}

// defaultTopGroups is how many groups a grouped metrics query keeps when it names no top_groups.
const defaultTopGroups = 20

func (s *ObservabilityServer) QueryMetrics(
	ctx context.Context,
	req *observabilityv1.QueryMetricsRequest,
) (*observabilityv1.QueryMetricsResponse, error) {
	return s.queryMetrics(ctx, req, chClient.MetricsQuery{ByPod: req.GetByPod()})
}

// queryMetrics reads req's params into split, which holds how the series divide.
func (s *ObservabilityServer) queryMetrics(
	ctx context.Context,
	req *observabilityv1.QueryMetricsRequest,
	split chClient.MetricsQuery,
) (*observabilityv1.QueryMetricsResponse, error) {
	if err := guardrails.ValidateMetricsRequest(req); err != nil {
		return nil, rpcerr.New(connect.CodeInvalidArgument, err)
	}
	scope, params := req.GetScope(), req.GetParams()
	if !s.platform && scope.GetWorkspaceId() == systemtenant.WorkspaceID {
		return nil, connect.NewError(connect.CodePermissionDenied, publicPermissionDenied).
			WithCause(authz.ErrEntityNotFound)
	}
	filter, err := parseFilter(params.GetQuery(), chClient.ValidateMetricsFilter)
	if err != nil {
		return nil, err
	}
	query := split
	query.EnvironmentID, query.ResourceIDs = scope.GetEnvironmentId(), slices.Clone(scope.GetResourceIds())
	if req.GetReadableResources() && len(scope.GetResourceIds()) == 0 {
		if s.clickhouse == nil {
			return nil, rpcerr.New(connect.CodeUnavailable, errObservabilityUnavailable)
		}
		workspace := uuid.MustParse(scope.GetWorkspaceId())
		ids, readErr := readableWorkspaceResources(ctx, s.authz, s.queries, workspace)
		if readErr != nil {
			return nil, readErr
		}
		for _, id := range ids {
			query.ResourceIDs = append(query.ResourceIDs, id.String())
		}
	} else if err = s.authorizeRead(ctx, scope); err != nil {
		return nil, err
	}
	start, err := s.keptStart(
		ctx, scope.GetWorkspaceId(), s.platform, metricRetention, params.GetStartTime().AsTime(),
	)
	if err != nil {
		return nil, err
	}
	if start.After(params.GetEndTime().AsTime()) {
		return &observabilityv1.QueryMetricsResponse{}, nil
	}
	query.QueryMetricsParams = proto.CloneOf(params)
	query.StartTime = timestamppb.New(start)
	query.WorkspaceID = queryWorkspace(scope.GetWorkspaceId(), s.platform)
	query.Filter.Query, query.Filter.Resources, err = s.resolveFilter(ctx, filter, scope.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	if query.GroupBy != observabilityv1.MetricGroup_METRIC_GROUP_UNSPECIFIED && query.TopGroups == 0 {
		query.TopGroups = defaultTopGroups
	}
	var bucketIDs map[string]string
	if !s.platform && slices.Contains(chClient.BucketUsageMetrics, params.GetMetricName()) {
		if bucketIDs, err = s.bucketUsageQuery(ctx, scope.GetWorkspaceId(), &query); err != nil {
			return nil, err
		}
	}
	series, err := s.clickhouse.QueryMetrics(ctx, &query)
	if err != nil {
		return nil, fmt.Errorf("query metrics: %w", err)
	}
	for _, one := range series {
		if id, ok := bucketIDs[one.GetResourceId()]; ok {
			one.ResourceId = id
		}
	}
	return &observabilityv1.QueryMetricsResponse{Series: series}, nil
}

var errBucketUsageShape = rpcerr.NewCoded(
	connect.CodeInvalidArgument,
	"bucket usage metrics read buckets of one environment by resource_ids, with max and without by_pod or sum_pods",
)

// readsBucketGauges reports whether query reads bucket usage gauges in the one way they hold: the
// largest sample of each interval, which shows a gap in their pod's reports as a gap, per bucket.
func readsBucketGauges(query *chClient.MetricsQuery) bool {
	perPod := query.ByPod || query.GetSumPods()
	return query.GetAggregation() == "max" && !perPod && len(query.ResourceIDs) > 0
}

// bucketUsageQuery points query at the usage gauges of the buckets it names, which the object store
// reports under the system tenant by bucket name, and returns each name's resource id.
func (s *ObservabilityServer) bucketUsageQuery(
	ctx context.Context,
	workspaceID string,
	query *chClient.MetricsQuery,
) (map[string]string, error) {
	if !readsBucketGauges(query) {
		return nil, errBucketUsageShape
	}
	requested := slices.Compact(slices.Sorted(slices.Values(query.ResourceIDs)))
	buckets, err := s.environmentBuckets(ctx, workspaceID, query.EnvironmentID, requested)
	if err != nil {
		return nil, err
	}
	if len(bucketNamesByResource(buckets)) != len(requested) {
		return nil, errBucketUsageShape
	}
	ids := make(map[string]string, len(buckets))
	names := make([]string, 0, len(buckets))
	for _, bucket := range buckets {
		ids[bucket.BucketName] = bucket.ResourceID.String()
		names = append(names, bucket.BucketName)
	}
	query.WorkspaceID, query.EnvironmentID, query.ResourceIDs, query.ByBucket = systemtenant.WorkspaceID, "", names, true
	query.Filter.Resources = withBucketNames(query.Filter.Resources, bucketNamesByResource(buckets))
	return ids, nil
}

// environmentBuckets reads the buckets among resourceIDs, or every bucket when there are none, in
// one environment of the workspace the caller is authorized for, or in every one when
// rawEnvironmentID is empty; a resource of another workspace is no bucket of it.
func (s *ObservabilityServer) environmentBuckets(
	ctx context.Context,
	rawWorkspaceID, rawEnvironmentID string,
	rawResourceIDs []string,
) ([]genDb.ListEnvironmentBucketsRow, error) {
	workspaceID, err := parseID("workspace_id", rawWorkspaceID)
	if err != nil {
		return nil, err
	}
	var environmentID *uuid.UUID
	if rawEnvironmentID != "" {
		id, parseErr := parseID("environment_id", rawEnvironmentID)
		if parseErr != nil {
			return nil, parseErr
		}
		environmentID = &id
	}
	if len(rawResourceIDs) == 0 {
		return s.scopeBuckets(ctx, workspaceID, environmentID)
	}
	resourceIDs := make([]uuid.UUID, len(rawResourceIDs))
	for i, raw := range rawResourceIDs {
		if resourceIDs[i], err = parseID("resource_ids", raw); err != nil {
			return nil, err
		}
	}
	buckets, err := s.queries.ListEnvironmentBuckets(ctx, genDb.ListEnvironmentBucketsParams{
		WorkspaceID: workspaceID, EnvironmentID: environmentID, ResourceIds: resourceIDs,
	})
	if err != nil {
		return nil, fmt.Errorf("list buckets: %w", err)
	}
	return buckets, nil
}

// scopeBuckets reads every bucket of the workspace, in one environment when environmentID is set.
func (s *ObservabilityServer) scopeBuckets(
	ctx context.Context,
	workspaceID uuid.UUID,
	environmentID *uuid.UUID,
) ([]genDb.ListEnvironmentBucketsRow, error) {
	rows, err := s.queries.ListScopeBuckets(ctx, genDb.ListScopeBucketsParams{
		WorkspaceID: workspaceID, EnvironmentID: environmentID,
	})
	if err != nil {
		return nil, fmt.Errorf("list buckets: %w", err)
	}
	buckets := make([]genDb.ListEnvironmentBucketsRow, len(rows))
	for i, row := range rows {
		buckets[i] = genDb.ListEnvironmentBucketsRow(row)
	}
	return buckets, nil
}

// bucketNamesByResource is the S3 names of each bucket, one per environment it holds, by resource ID.
func bucketNamesByResource(buckets []genDb.ListEnvironmentBucketsRow) map[string][]string {
	names := make(map[string][]string, len(buckets))
	for _, bucket := range buckets {
		id := bucket.ResourceID.String()
		names[id] = append(names[id], bucket.BucketName)
	}
	return names
}

func (s *ObservabilityServer) QueryRequestMetrics(
	ctx context.Context,
	req *observabilityv1.QueryRequestMetricsRequest,
) (*observabilityv1.QueryRequestMetricsResponse, error) {
	if err := guardrails.ValidateRequestMetricsRequest(req, s.cfg.Limits); err != nil {
		return nil, rpcerr.New(connect.CodeInvalidArgument, err)
	}
	query, resources, err := s.parseQuery(ctx, req.GetQuery(), chClient.ValidateMetricsFilter, &observabilityv1.Scope{
		WorkspaceId:   req.GetWorkspaceId(),
		EnvironmentId: req.GetEnvironmentId(),
		ResourceIds:   req.GetResourceIds(),
	})
	if err != nil {
		return nil, err
	}
	start, err := s.keptStart(ctx, req.GetWorkspaceId(), false, metricRetention, req.GetStartTime().AsTime())
	if err != nil {
		return nil, err
	}
	if start.After(req.GetEndTime().AsTime()) {
		return &observabilityv1.QueryRequestMetricsResponse{}, nil
	}
	buckets, err := s.environmentBuckets(ctx, req.GetWorkspaceId(), req.GetEnvironmentId(), req.GetResourceIds())
	if err != nil {
		return nil, err
	}
	names := bucketNamesByResource(buckets)
	req.StartTime = timestamppb.New(start)
	filter := chClient.MetricsFilter{Query: query, Resources: withBucketNames(resources, names)}
	response, err := s.clickhouse.QueryRequestMetrics(ctx, req, names, filter, s.cfg.RequestMetricsLimits)
	if errors.Is(err, chClient.ErrRequestMetricsTooBroad) {
		return nil, connect.NewError(connect.CodeFailedPrecondition, publicPathBreakdownTooBroad).
			WithCause(err)
	}
	return response, err
}

func (s *ObservabilityServer) ListTraces(
	ctx context.Context,
	req *observabilityv1.ListTracesRequest,
) (*observabilityv1.ListTracesResponse, error) {
	if err := guardrails.ValidateListTracesRequest(req); err != nil {
		return nil, rpcerr.New(connect.CodeInvalidArgument, err)
	}
	scope, params := req.GetScope(), req.GetParams()
	filter, err := s.traceFilter(ctx, scope, params.GetQuery())
	if err != nil {
		return nil, err
	}
	start := params.GetStartTime().AsTime()
	start, err = s.keptStart(ctx, scope.GetWorkspaceId(), s.platform, traceRetention, start)
	if err != nil {
		return nil, err
	}
	if start.After(params.GetEndTime().AsTime()) {
		return &observabilityv1.ListTracesResponse{}, nil
	}
	params.StartTime = timestamppb.New(start)
	needsResourceNames := params.GetOrderBy() == observabilityv1.TraceOrder_TRACE_ORDER_RESOURCE &&
		len(filter.Resources) == 0
	if needsResourceNames && !s.platform {
		filter.Resources, err = s.resourceNames(ctx, scope.GetWorkspaceId())
		if err != nil {
			return nil, err
		}
	}
	response, err := s.clickhouse.ListTraces(ctx, req, filter, normalizePageSize(params.GetPageSize()))
	if errors.Is(err, chClient.ErrInvalidTracePageToken) {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidPageToken).WithCause(err)
	}
	if err != nil {
		return nil, fmt.Errorf("list traces: %w", err)
	}
	return response, nil
}

func (s *ObservabilityServer) QueryTraceBuckets(
	ctx context.Context,
	req *observabilityv1.QueryTraceBucketsRequest,
) (*observabilityv1.QueryTraceBucketsResponse, error) {
	if err := guardrails.ValidateTraceBucketsRequest(req, s.cfg.Limits); err != nil {
		return nil, rpcerr.New(connect.CodeInvalidArgument, err)
	}
	scope, params := req.GetScope(), req.GetParams()
	filter, err := s.traceFilter(ctx, scope, params.GetQuery())
	if err != nil {
		return nil, err
	}
	start := params.GetStartTime().AsTime()
	start, err = s.keptStart(ctx, scope.GetWorkspaceId(), s.platform, traceRetention, start)
	if err != nil {
		return nil, err
	}
	if start.After(params.GetEndTime().AsTime()) {
		return &observabilityv1.QueryTraceBucketsResponse{}, nil
	}
	params.StartTime = timestamppb.New(start)
	response, err := s.clickhouse.QueryTraceBuckets(ctx, req, filter)
	if err != nil {
		return nil, fmt.Errorf("query trace buckets: %w", err)
	}
	return response, nil
}

// traceFilter parses text, authorizes the caller and returns the filter to apply.
func (s *ObservabilityServer) traceFilter(
	ctx context.Context,
	scope *observabilityv1.Scope,
	text string,
) (chClient.TraceFilter, error) {
	query, resources, err := s.parseQuery(ctx, text, chClient.ValidateTraceFilter, scope)
	if err != nil {
		return chClient.TraceFilter{}, err
	}
	scope.WorkspaceId = queryWorkspace(scope.GetWorkspaceId(), s.platform)
	return chClient.TraceFilter{Query: query, Resources: resources}, nil
}

func (s *ObservabilityServer) GetTrace(
	ctx context.Context,
	req *observabilityv1.GetTraceRequest,
) (*observabilityv1.GetTraceResponse, error) {
	if err := guardrails.ValidateScope(req.GetScope()); err != nil {
		return nil, rpcerr.New(connect.CodeInvalidArgument, err)
	}
	scope := req.GetScope()
	if err := s.authorizeRead(ctx, scope); err != nil {
		return nil, err
	}
	scope.WorkspaceId = queryWorkspace(scope.GetWorkspaceId(), s.platform)
	response, err := s.clickhouse.GetTrace(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("get trace: %w", err)
	}
	return response, nil
}

// QueryServiceMap reads the lines between the resources the environment holds, of those the scope names.
func (s *ObservabilityServer) QueryServiceMap(
	ctx context.Context,
	req *observabilityv1.QueryServiceMapRequest,
) (*observabilityv1.QueryServiceMapResponse, error) {
	if err := guardrails.ValidateServiceMapRequest(req); err != nil {
		return nil, rpcerr.New(connect.CodeInvalidArgument, err)
	}
	scope := req.GetScope()
	if err := s.authorizeRead(ctx, scope); err != nil {
		return nil, err
	}
	start, err := s.keptStart(ctx, scope.GetWorkspaceId(), s.platform, traceRetention, req.GetStartTime().AsTime())
	if err != nil {
		return nil, err
	}
	end := req.GetEndTime().AsTime()
	if now := time.Now(); end.After(now) {
		end = now
	}
	if start.After(end) {
		return &observabilityv1.QueryServiceMapResponse{}, nil
	}
	resources, err := s.environmentResources(ctx, scope)
	if err != nil {
		return nil, err
	}
	response, err := s.clickhouse.QueryServiceMap(ctx, chClient.ServiceMapQuery{
		WorkspaceID:   scope.GetWorkspaceId(),
		EnvironmentID: scope.GetEnvironmentId(),
		Resources:     resources,
		Start:         start,
		End:           end,
	})
	if err != nil {
		return nil, fmt.Errorf("query service map: %w", err)
	}
	return response, nil
}

// environmentResources lists the resources configured in the scope's environment, of those the scope
// names when it names any.
func (s *ObservabilityServer) environmentResources(
	ctx context.Context,
	scope *observabilityv1.Scope,
) ([]chClient.ResourceName, error) {
	params := genDb.ListEnvironmentResourceSlugsParams{
		WorkspaceID:   uuid.MustParse(scope.GetWorkspaceId()),
		EnvironmentID: uuid.MustParse(scope.GetEnvironmentId()),
	}
	for _, id := range scope.GetResourceIds() {
		params.ResourceIds = append(params.ResourceIds, uuid.MustParse(id))
	}
	rows, err := s.queries.ListEnvironmentResourceSlugs(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("list environment resources: %w", err)
	}
	resources := make([]chClient.ResourceName, len(rows))
	for i, row := range rows {
		resources[i] = chClient.ResourceName{ID: row.ID.String(), Name: row.Slug}
	}
	return resources, nil
}

// authorizeRead checks that the caller can read the workspace or, for a scope that names
// resources, every named resource. Every ClickHouse query also filters on the workspace, so a
// named resource from another workspace matches no rows. The installation scope needs system read;
// no workspace has the system tenant's ID.
func (s *ObservabilityServer) authorizeRead(ctx context.Context, scope *observabilityv1.Scope) error {
	if s.clickhouse == nil {
		return rpcerr.New(connect.CodeUnavailable, errObservabilityUnavailable)
	}
	p, err := principalFrom(ctx)
	if err != nil {
		return err
	}
	if s.platform {
		return s.authorizeSystemRead(ctx, p.Scopes)
	}
	workspaceID := scope.GetWorkspaceId()
	if workspaceID == systemtenant.WorkspaceID {
		return connect.NewError(connect.CodePermissionDenied, publicPermissionDenied).
			WithCause(authz.ErrEntityNotFound)
	}
	workspace, err := parseID("workspace_id", workspaceID)
	if err != nil {
		return err
	}
	resources := make([]uuid.UUID, len(scope.GetResourceIds()))
	for i, raw := range scope.GetResourceIds() {
		if resources[i], err = parseID("resource_ids", raw); err != nil {
			return err
		}
	}
	err = s.canRead(ctx, p.Scopes, workspace, resources)
	if accessDenied(err) {
		return permissionDenied(err)
	}
	if err != nil {
		return fmt.Errorf("check access: %w", err)
	}
	return nil
}

func (s *ObservabilityServer) authorizeSystemRead(
	ctx context.Context,
	scopes []genDb.EntityScope,
) error {
	err := s.authz.Check(ctx, scopes, actions.NewSystem(actions.ReadSystemTelemetry))
	if accessDenied(err) {
		return connect.NewError(connect.CodePermissionDenied, publicPermissionDenied).WithCause(err)
	}
	if err != nil {
		return fmt.Errorf("check access: %w", err)
	}
	return nil
}

// queryWorkspace is the workspace ID ClickHouse stores the request's scope under.
func queryWorkspace(workspaceID string, installation bool) string {
	if installation {
		return systemtenant.WorkspaceID
	}
	return workspaceID
}

// systemQuery rejects the workspace fields and number comparisons a system query cannot use, and
// reads component, cluster and node as the attributes of Loco's own telemetry that name them.
func systemQuery(expr logquery.Expr) (logquery.Expr, error) {
	err := logquery.CheckFields(expr, func(field logquery.Field) error {
		if slices.Contains(workspaceOnlyLogFields, field.Key) {
			return &logquery.SyntaxError{
				Position: field.Position,
				Message:  field.Key + " applies to workspaces, not to the installation scope",
			}
		}
		return nil
	})
	if err == nil {
		err = chClient.ValidateSystemFilter(expr)
	}
	if err != nil {
		return nil, err
	}
	return chClient.SystemFields(expr), nil
}

// canRead checks the resources one by one, so the cap bounds the lookups one request can cause.
func (s *ObservabilityServer) canRead(
	ctx context.Context,
	scopes []genDb.EntityScope,
	workspace uuid.UUID,
	resources []uuid.UUID,
) error {
	err := s.authz.Check(ctx, scopes, actions.New(actions.ReadWorkspaceTelemetry, workspace))
	if !accessDenied(err) || len(resources) == 0 {
		return err
	}
	if len(resources) > maxResourceReadChecks {
		return fmt.Errorf("%w: %d resources named, at most %d",
			authz.ErrInsufficientPermissions, len(resources), maxResourceReadChecks)
	}
	for _, id := range resources {
		if err := s.authz.Check(ctx, scopes, actions.New(actions.ReadResourceTelemetry, id)); err != nil {
			return err
		}
	}
	return nil
}

// keptStart returns start, or the oldest time the scope keeps signal for when start is older.
func (s *ObservabilityServer) keptStart(
	ctx context.Context,
	workspaceID string,
	installation bool,
	signal retentionSignal,
	start time.Time,
) (time.Time, error) {
	days := s.cfg.SystemRetentionDays
	if !installation {
		workspace, err := parseID("workspace_id", workspaceID)
		if err != nil {
			return time.Time{}, err
		}
		retention, err := effectiveRetentions(ctx, s.queries, s.cfg.CountLimits, []uuid.UUID{workspace})
		if err != nil {
			return time.Time{}, connect.NewError(connect.CodeUnavailable, publicRequestFailed).WithCause(err)
		}
		own, ok := retention[workspace]
		if !ok {
			return time.Time{}, connect.NewError(connect.CodeUnavailable, publicRequestFailed).
				WithCause(fmt.Errorf("workspace %s has no retention row", workspace))
		}
		days = **signal.days(own)
	}
	oldest := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	if start.Before(oldest) {
		return oldest, nil
	}
	return start, nil
}
