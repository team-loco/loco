package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/validate"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/interceptor"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/guardrails"
	"github.com/team-loco/loco/api/reqctx"
	"github.com/team-loco/loco/gen/go/loco/admin/v1/adminv1connect"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/gen/go/loco/observability/v1/observabilityv1connect"
	"github.com/team-loco/loco/internal/bearer"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/logquery"
)

const (
	observabilityTestWorkspace = "01a11886-e710-7fc9-a6e9-5e0c367f2cd0"
	observabilityTestTraceID   = "0123456789abcdef0123456789abcdef"
	unreachableClickHouseURL   = "clickhouse://127.0.0.1:1"
	unreachableClickHouseDB    = "loco_obs"
	observabilityTestConns     = 2
	observabilityTestTimeout   = 10 * time.Second
	observabilityTestCaller    = "caller"
)

var observabilityTestConfig = ObservabilityConfig{
	Limits:          guardrails.Limits{DefaultLimit: 1, MaxLimit: 2, MaxBuckets: 60},
	MaxTailDuration: time.Minute,
	RequestMetricsLimits: chClient.RequestMetricsLimits{
		MaxGroups:      10000,
		MaxMemoryBytes: 256 * 1024 * 1024,
		MaxRowsRead:    10000000,
	},
	CountLimits:         limits.Defaults(),
	SystemRetentionDays: 30,
}

type observabilityClient struct {
	observabilityv1connect.ObservabilityServiceClient
	admin adminv1connect.ObservabilityAdminServiceClient
}

// observabilityTestClient serves server behind the authenticated server's error and validation
// interceptors. A bearer token names its caller's scopes in callers; an unknown token is a caller
// with no scopes and a missing one has no principal.
func observabilityTestClient(
	t *testing.T,
	server *ObservabilityServer,
	callers map[string][]genDb.EntityScope,
) observabilityClient {
	t.Helper()
	httpServer := httptest.NewServer(observabilityTestHandler(server, callers))
	t.Cleanup(httpServer.Close)
	transport := connecthttp.NewTransport(httpServer.Client(), httpServer.URL)
	client := connect.NewClient(transport)
	return observabilityClient{
		ObservabilityServiceClient: observabilityv1connect.NewObservabilityServiceClient(client),
		admin:                      adminv1connect.NewObservabilityAdminServiceClient(client),
	}
}

func observabilityAdminTestClient(
	t *testing.T,
	server *ObservabilityServer,
	callers map[string][]genDb.EntityScope,
) adminv1connect.ObservabilityAdminServiceClient {
	t.Helper()
	httpServer := httptest.NewServer(observabilityTestHandler(server, callers))
	t.Cleanup(httpServer.Close)
	return adminv1connect.NewObservabilityAdminServiceClient(
		connect.NewClient(connecthttp.NewTransport(httpServer.Client(), httpServer.URL)),
	)
}

func observabilityTestHandler(server *ObservabilityServer, callers map[string][]genDb.EntityScope) http.Handler {
	principals := func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			info, _ := connect.CallInfoForServerContext(ctx)
			if token, ok := bearer.FromHeader(info.RequestHeader()); ok {
				ctx = streamTestContext(ctx, reqctx.Principal{Scopes: callers[token]})
			}
			return next(ctx, spec, stream)
		}
	}
	rpcServer := connect.NewServer(interceptor.NewErrorInterceptor(), principals, validate.NewServerInterceptor())
	observabilityv1connect.RegisterObservabilityServiceHandler(rpcServer, server)
	adminv1connect.RegisterObservabilityAdminServiceHandler(rpcServer, NewObservabilityAdminServer(server))
	mux := http.NewServeMux()
	connecthttp.Mount(mux, rpcServer)
	return mux
}

func callerContext(t *testing.T, token string) context.Context {
	t.Helper()
	ctx, info := connect.NewClientContext(t.Context())
	if token != "" {
		info.RequestHeader().Set("Authorization", bearer.Header(token))
	}
	return ctx
}

// unreachableClickHouse fails every query, so a request that passes validation and authorization
// ends as Internal instead of the code its own checks would return.
func unreachableClickHouse(t *testing.T) *chClient.Client {
	t.Helper()
	client, err := chClient.NewClient(
		unreachableClickHouseURL,
		unreachableClickHouseDB,
		observabilityTestConns,
		observabilityTestTimeout,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

// unreachableAuthorizer fails every lookup it needs the database for, so a request that reaches
// it ends as Internal.
func unreachableAuthorizer(t *testing.T) *authz.Authorizer {
	t.Helper()
	pool := dbtest.ClosedPool(t)
	return authz.New(genDb.New(pool))
}

func TestObservabilityIsUnavailableWithoutClickHouse(t *testing.T) {
	t.Parallel()
	client := observabilityTestClient(
		t,
		NewObservabilityServer(nil, unreachableAuthorizer(t), nil, observabilityTestConfig),
		nil,
	)
	now := time.Now()
	_, err := client.QueryLogs(callerContext(t, observabilityTestCaller), &observabilityv1.QueryLogsRequest{
		Scope: &observabilityv1.Scope{WorkspaceId: observabilityTestWorkspace},
		Params: &observabilityv1.QueryLogsParams{
			StartTime: timestamppb.New(now.Add(-time.Minute)),
			EndTime:   timestamppb.New(now),
		},
	})
	if connect.CodeOf(err) != connect.CodeUnavailable {
		t.Fatalf("error = %v, want unavailable", err)
	}
}

func TestQueriesWithMalformedIDsFailBeforeThePermissionCheck(t *testing.T) {
	t.Parallel()
	server := NewObservabilityServer(unreachableClickHouse(t), unreachableAuthorizer(t), nil, observabilityTestConfig)
	client := observabilityTestClient(t, server, nil)
	now := time.Now()
	query := func(workspace string, resources []string) error {
		_, err := client.QueryLogs(callerContext(t, observabilityTestCaller), &observabilityv1.QueryLogsRequest{
			Scope: &observabilityv1.Scope{WorkspaceId: workspace, ResourceIds: resources},
			Params: &observabilityv1.QueryLogsParams{
				StartTime: timestamppb.New(now.Add(-time.Minute)),
				EndTime:   timestamppb.New(now),
			},
		})
		return err
	}
	for name, tc := range map[string]struct {
		workspace string
		resources []string
	}{
		"non-UUID workspace":  {workspace: "not-a-uuid"},
		"uppercase workspace": {workspace: strings.ToUpper(observabilityTestWorkspace)},
		"braced workspace":    {workspace: "{" + observabilityTestWorkspace + "}"},
		"unhyphenated":        {workspace: strings.ReplaceAll(observabilityTestWorkspace, "-", "")},
		"non-UUID resource":   {workspace: observabilityTestWorkspace, resources: []string{"resource"}},
		"uppercase resource ID": {
			workspace: observabilityTestWorkspace,
			resources: []string{strings.ToUpper(observabilityTestWorkspace)},
		},
	} {
		if err := query(tc.workspace, tc.resources); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: error = %v, want invalid_argument", name, err)
		}
	}
	// A well-formed request reaches the permission check, whose database is unreachable.
	if err := query(observabilityTestWorkspace, nil); connect.CodeOf(err) != connect.CodeInternal {
		t.Fatalf("canonical workspace: error = %v, want internal", err)
	}
}

func TestTraceSummaryValidation(t *testing.T) {
	t.Parallel()
	server := NewObservabilityServer(unreachableClickHouse(t), unreachableAuthorizer(t), nil, observabilityTestConfig)
	client := observabilityTestClient(t, server, nil)
	for _, tc := range []struct {
		name   string
		change func(*observabilityv1.ListTracesRequest)
	}{
		{"excessive page size", func(r *observabilityv1.ListTracesRequest) { r.Params.PageSize = 201 }},
		{"invalid order", func(r *observabilityv1.ListTracesRequest) {
			r.Params.OrderBy = observabilityv1.TraceOrder(99)
		}},
		{"long query", func(r *observabilityv1.ListTracesRequest) {
			r.Params.Query = strings.Repeat("a", logquery.MaxLength+1)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := &observabilityv1.ListTracesRequest{
				Params: &observabilityv1.ListTracesParams{
					StartTime: timestamppb.New(time.Now().Add(-time.Minute)),
					EndTime:   timestamppb.Now(),
				},
				Scope: &observabilityv1.Scope{WorkspaceId: observabilityTestWorkspace},
			}
			tc.change(req)
			_, err := client.ListTraces(callerContext(t, observabilityTestCaller), req)
			if connect.CodeOf(err) != connect.CodeInvalidArgument {
				t.Fatalf("error: %v", err)
			}
		})
	}
}

func TestTraceBucketValidation(t *testing.T) {
	t.Parallel()
	server := NewObservabilityServer(unreachableClickHouse(t), unreachableAuthorizer(t), nil, observabilityTestConfig)
	client := observabilityTestClient(t, server, nil)
	end := time.Now().Truncate(time.Minute)
	for _, tc := range []struct {
		name     string
		interval int32
		span     time.Duration
		code     connect.Code
	}{
		{"no interval", 0, time.Minute, connect.CodeInvalidArgument},
		{"at the bucket limit", 1, 59 * time.Second, connect.CodeInternal},
		{"over the bucket limit", 1, time.Minute, connect.CodeInvalidArgument},
		{"over the time range", 60, 2 * time.Hour, connect.CodeInvalidArgument},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := &observabilityv1.QueryTraceBucketsRequest{
				Params: &observabilityv1.QueryTraceBucketsParams{
					StartTime:       timestamppb.New(end.Add(-tc.span)),
					EndTime:         timestamppb.New(end),
					IntervalSeconds: tc.interval,
				},
				Scope: &observabilityv1.Scope{WorkspaceId: observabilityTestWorkspace},
			}
			_, err := client.QueryTraceBuckets(callerContext(t, observabilityTestCaller), req)
			if connect.CodeOf(err) != tc.code {
				t.Fatalf("error = %v, want %v", err, tc.code)
			}
		})
	}
}

func TestGetTraceRequiresTraceID(t *testing.T) {
	t.Parallel()
	server := NewObservabilityServer(unreachableClickHouse(t), unreachableAuthorizer(t), nil, observabilityTestConfig)
	client := observabilityTestClient(t, server, nil)
	malformed := []string{"", "abcd", "00000000000000000000000000000000", strings.ToUpper(observabilityTestTraceID)}
	for _, id := range malformed {
		_, err := client.GetTrace(callerContext(t, observabilityTestCaller), &observabilityv1.GetTraceRequest{
			Params: &observabilityv1.GetTraceParams{
				TraceId: id,
			},
			Scope: &observabilityv1.Scope{WorkspaceId: observabilityTestWorkspace},
		})
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Fatalf("trace %q: %v", id, err)
		}
	}
}

func TestTailLoopEndsTheStreamWhenAPollFails(t *testing.T) {
	t.Parallel()
	server := NewObservabilityServer(unreachableClickHouse(t), nil, nil, ObservabilityConfig{})
	start := time.Now()
	err := tailLoop(t.Context(), logPoll(server), func() error { return nil })
	if err == nil {
		t.Fatal("failed poll ended the tail without an error")
	}
	if elapsed := time.Since(start); elapsed > tailLoopReturnLimit {
		t.Fatalf("tail returned after %v, want under %v", elapsed, tailLoopReturnLimit)
	}
}

func TestLogBucketValidation(t *testing.T) {
	t.Parallel()
	server := NewObservabilityServer(unreachableClickHouse(t), unreachableAuthorizer(t), nil, observabilityTestConfig)
	client := observabilityTestClient(t, server, nil)
	for _, tc := range []struct {
		name   string
		change func(*observabilityv1.QueryLogBucketsRequest)
	}{
		{"zero interval", func(r *observabilityv1.QueryLogBucketsRequest) { r.Params.IntervalSeconds = 0 }},
		{"too many buckets", func(r *observabilityv1.QueryLogBucketsRequest) { r.Params.IntervalSeconds = 1 }},
		{"unknown group", func(r *observabilityv1.QueryLogBucketsRequest) { r.Params.GroupBy = 99 }},
		{"unspecified group", func(r *observabilityv1.QueryLogBucketsRequest) { r.Params.GroupBy = 0 }},
		{"uppercase workspace", func(r *observabilityv1.QueryLogBucketsRequest) {
			r.Scope.WorkspaceId = strings.ToUpper(r.GetScope().GetWorkspaceId())
		}},
		{"invalid query", func(r *observabilityv1.QueryLogBucketsRequest) { r.Params.Query = "(" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := &observabilityv1.QueryLogBucketsRequest{
				Scope: &observabilityv1.Scope{WorkspaceId: observabilityTestWorkspace},
				Params: &observabilityv1.QueryLogBucketsParams{
					StartTime:       timestamppb.New(time.Now().Add(-2 * time.Minute)),
					EndTime:         timestamppb.Now(),
					IntervalSeconds: 60,
					GroupBy:         observabilityv1.LogBucketGroup_LOG_BUCKET_GROUP_LEVEL,
				},
			}
			tc.change(req)
			_, err := client.QueryLogBuckets(callerContext(t, observabilityTestCaller), req)
			if connect.CodeOf(err) != connect.CodeInvalidArgument {
				t.Fatalf("error = %v, want invalid_argument", err)
			}
		})
	}
}

func TestGuardrailRejectionsNameTheProblem(t *testing.T) {
	t.Parallel()
	server := NewObservabilityServer(unreachableClickHouse(t), unreachableAuthorizer(t), nil, observabilityTestConfig)
	client := observabilityTestClient(t, server, nil)
	ctx := callerContext(t, observabilityTestCaller)
	upper := strings.ToUpper(observabilityTestWorkspace)
	end := time.Now().Truncate(time.Minute)
	start, stop := timestamppb.New(end.Add(-time.Minute)), timestamppb.New(end)
	upperScope := &observabilityv1.Scope{WorkspaceId: upper}
	const (
		lowercaseIDs       = "IDs must be lowercase UUIDs"
		sumPodsAggregation = "avg"
	)
	for name, tc := range map[string]struct {
		call func() error
		want string
	}{
		"summed limit utilization": {
			call: func() error {
				_, err := client.QueryMetrics(ctx, &observabilityv1.QueryMetricsRequest{
					Scope: &observabilityv1.Scope{WorkspaceId: observabilityTestWorkspace},
					Params: &observabilityv1.QueryMetricsParams{
						StartTime:       start,
						EndTime:         stop,
						MetricName:      "k8s.pod.cpu.limit.utilization",
						IntervalSeconds: 60,
						Aggregation:     sumPodsAggregation,
						SumPods:         true,
					},
				})
				return err
			},
			want: "pod limit metrics exclude sum_pods, rate and sum: k8s.pod.cpu.limit.utilization",
		},
		"too many trace buckets": {
			call: func() error {
				_, err := client.QueryTraceBuckets(ctx, &observabilityv1.QueryTraceBucketsRequest{
					Params: &observabilityv1.QueryTraceBucketsParams{
						StartTime:       start,
						EndTime:         stop,
						IntervalSeconds: 1,
					},
					Scope: &observabilityv1.Scope{WorkspaceId: observabilityTestWorkspace},
				})
				return err
			},
			want: "time range holds too many buckets: 61, at most 60",
		},
		"logs with an uppercase workspace": {
			call: func() error {
				_, err := client.QueryLogs(ctx, &observabilityv1.QueryLogsRequest{
					Scope: &observabilityv1.Scope{WorkspaceId: upper},
					Params: &observabilityv1.QueryLogsParams{
						StartTime: start,
						EndTime:   stop,
					},
				})
				return err
			},
			want: lowercaseIDs,
		},
		"log buckets with an uppercase workspace": {
			call: func() error {
				_, err := client.QueryLogBuckets(ctx, &observabilityv1.QueryLogBucketsRequest{
					Scope: &observabilityv1.Scope{WorkspaceId: upper},
					Params: &observabilityv1.QueryLogBucketsParams{
						StartTime:       start,
						EndTime:         stop,
						IntervalSeconds: 60,
						GroupBy:         observabilityv1.LogBucketGroup_LOG_BUCKET_GROUP_LEVEL,
					},
				})
				return err
			},
			want: lowercaseIDs,
		},
		"tail with an uppercase workspace": {
			call: func() error {
				stream, err := client.TailLogs(ctx, &observabilityv1.TailLogsRequest{
					Scope: &observabilityv1.Scope{WorkspaceId: upper},
				})
				if err != nil {
					return err
				}
				_, err = stream.Receive()
				return err
			},
			want: lowercaseIDs,
		},
		"tail with a malformed cursor": {
			call: func() error {
				stream, err := client.TailLogs(ctx, &observabilityv1.TailLogsRequest{
					Scope:  &observabilityv1.Scope{WorkspaceId: observabilityTestWorkspace},
					Params: &observabilityv1.TailLogsParams{Cursor: "not-a-cursor"},
				})
				if err != nil {
					return err
				}
				_, err = stream.Receive()
				return err
			},
			want: "invalid tail cursor",
		},
		"tail with a trace tail's cursor": {
			call: func() error {
				stream, err := client.TailLogs(ctx, &observabilityv1.TailLogsRequest{
					Scope: &observabilityv1.Scope{WorkspaceId: observabilityTestWorkspace},
					Params: &observabilityv1.TailLogsParams{
						Cursor: chClient.NewTailCursor(chClient.TailTraces, time.Now()).Encode(),
					},
				})
				if err != nil {
					return err
				}
				_, err = stream.Receive()
				return err
			},
			want: "invalid tail cursor",
		},
		"tail with a cursor and a start time": {
			call: func() error {
				stream, err := client.TailLogs(ctx, &observabilityv1.TailLogsRequest{
					Scope: &observabilityv1.Scope{WorkspaceId: observabilityTestWorkspace},
					Params: &observabilityv1.TailLogsParams{
						Cursor:    chClient.NewTailCursor(chClient.TailLogs, time.Now()).Encode(),
						StartTime: start,
					},
				})
				if err != nil {
					return err
				}
				_, err = stream.Receive()
				return err
			},
			want: "validation error: params: cursor and start_time cannot both be set",
		},
		"request metrics with an uppercase workspace": {
			call: func() error {
				_, err := client.QueryRequestMetrics(ctx, &observabilityv1.QueryRequestMetricsRequest{
					WorkspaceId: upper, EnvironmentId: observabilityTestWorkspace, ResourceIds: []string{observabilityTestWorkspace},
					StartTime: start, EndTime: stop, IntervalSeconds: 60,
				})
				return err
			},
			want: lowercaseIDs,
		},
		"traces with an uppercase workspace": {
			call: func() error {
				_, err := client.ListTraces(ctx, &observabilityv1.ListTracesRequest{
					Params: &observabilityv1.ListTracesParams{
						StartTime: start,
						EndTime:   stop,
					},
					Scope: upperScope,
				})
				return err
			},
			want: lowercaseIDs,
		},
		"trace with an uppercase workspace": {
			call: func() error {
				_, err := client.GetTrace(ctx, &observabilityv1.GetTraceRequest{
					Params: &observabilityv1.GetTraceParams{
						TraceId: observabilityTestTraceID,
					},
					Scope: upperScope,
				})
				return err
			},
			want: lowercaseIDs,
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.call()
			failure, ok := errors.AsType[*connect.Error](err)
			if !ok || failure.Code() != connect.CodeInvalidArgument || failure.Message() != tc.want {
				t.Fatalf("error = %v, want invalid_argument %q", err, tc.want)
			}
		})
	}
}

// logPoll polls a log tail of every workspace's lines from now on and discards what it reads.
func logPoll(server *ObservabilityServer) func(context.Context) (int, error) {
	cursor := chClient.NewTailCursor(chClient.TailLogs, time.Now())
	return func(ctx context.Context) (int, error) {
		return server.pollTailLogs(ctx, tailQuery("", "", time.Now()), cursor,
			func(*observabilityv1.TailLogsResponse) error { return nil })
	}
}
