package service

import (
	"context"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/systemtenant"
)

const (
	workspaceReader = "workspace-reader"
	orgReader       = "org-reader"
	resourceReader  = "resource-reader"
	workspaceWriter = "workspace-writer"
	stranger        = "stranger"
	systemReader    = "system-reader"
	systemAdmin     = "system-admin"
)

// observabilityFixture is an organization with two workspaces; the first holds two resources.
type observabilityFixture struct {
	org             uuid.UUID
	workspace       uuid.UUID
	otherWorkspace  uuid.UUID
	resource        uuid.UUID
	otherResource   uuid.UUID
	foreignResource uuid.UUID
	callers         map[string][]genDb.EntityScope
	authorizer      *authz.Authorizer
	queries         *genDb.Queries
	tenant          tenant
}

func newObservabilityFixture(t *testing.T) *observabilityFixture {
	t.Helper()
	pool := dbtest.NewPool(t)
	queries := genDb.New(pool)
	f := &observabilityFixture{authorizer: authz.New(queries), queries: queries}
	tn := seedTenant(t, pool, queries, "observability@example.com", "org")
	f.tenant = tn
	f.org = tn.orgID
	f.workspace = tn.workspace(t, "ws")
	f.otherWorkspace = tn.workspace(t, "other")
	f.resource = tn.resource(t, f.workspace, "web", &resourcev1.ServiceSpec{})
	f.otherResource = tn.resource(t, f.workspace, "worker", &resourcev1.ServiceSpec{})
	f.foreignResource = tn.resource(t, f.otherWorkspace, "foreign", &resourcev1.ServiceSpec{})
	f.callers = map[string][]genDb.EntityScope{
		workspaceReader: {{EntityType: genDb.EntityTypeWorkspace, EntityID: f.workspace, Scope: genDb.ScopeRead}},
		orgReader:       {{EntityType: genDb.EntityTypeOrganization, EntityID: f.org, Scope: genDb.ScopeRead}},
		resourceReader:  {{EntityType: genDb.EntityTypeResource, EntityID: f.resource, Scope: genDb.ScopeRead}},
		workspaceWriter: {{EntityType: genDb.EntityTypeWorkspace, EntityID: f.workspace, Scope: genDb.ScopeWrite}},
		systemReader:    {{EntityType: genDb.EntityTypeSystem, EntityID: uuid.Nil, Scope: genDb.ScopeRead}},
		systemAdmin:     {{EntityType: genDb.EntityTypeSystem, EntityID: uuid.Nil, Scope: genDb.ScopeAdmin}},
	}
	return f
}

func (f *observabilityFixture) client(t *testing.T, clickhouse *chClient.Client) observabilityClient {
	t.Helper()
	return observabilityTestClient(
		t,
		NewObservabilityServer(clickhouse, f.authorizer, f.queries, observabilityTestConfig),
		f.callers,
	)
}

// A read call's workspace argument is a workspace ID or one of these scope selections.
const (
	installationScope = "installation"
	noScope           = "neither"
)

func scopeWorkspace(scope string) string {
	switch scope {
	case installationScope, noScope:
		return ""
	}
	return scope
}

func traceScope(workspace string, resources []string) *observabilityv1.Scope {
	return &observabilityv1.Scope{
		WorkspaceId: scopeWorkspace(workspace), ResourceIds: resources,
	}
}

type readCall func(ctx context.Context, client observabilityClient, workspace string, resources []string) error

func readCalls() map[string]readCall {
	window := func() (*timestamppb.Timestamp, *timestamppb.Timestamp) {
		now := time.Now()
		return timestamppb.New(now.Add(-time.Minute)), timestamppb.New(now)
	}
	return map[string]readCall{
		"QueryLogs": func(ctx context.Context, client observabilityClient, workspace string, resources []string) error {
			start, end := window()
			if workspace == installationScope {
				_, err := client.admin.QueryLogs(ctx, &adminv1.QueryLogsRequest{
					Params: &observabilityv1.QueryLogsParams{
						StartTime: start,
						EndTime:   end,
					},
				})
				return err
			}

			_, err := client.QueryLogs(ctx, &observabilityv1.QueryLogsRequest{
				Scope: &observabilityv1.Scope{WorkspaceId: scopeWorkspace(workspace), ResourceIds: resources},
				Params: &observabilityv1.QueryLogsParams{
					StartTime: start,
					EndTime:   end,
				},
			})
			return err
		},
		"TailLogs": func(ctx context.Context, client observabilityClient, workspace string, resources []string) error {
			if workspace == installationScope {
				stream, err := client.admin.TailLogs(ctx, &adminv1.TailLogsRequest{})
				if err != nil {
					return err
				}
				defer stream.Close()
				_, err = stream.Receive()
				return err
			}

			stream, err := client.TailLogs(ctx, &observabilityv1.TailLogsRequest{
				Scope: &observabilityv1.Scope{WorkspaceId: scopeWorkspace(workspace), ResourceIds: resources},
			})
			if err != nil {
				return err
			}
			defer stream.Close()
			_, err = stream.Receive()
			return err
		},
		metricsRPC: func(ctx context.Context, client observabilityClient, workspace string, resources []string) error {
			start, end := window()
			if workspace == installationScope {
				_, err := client.admin.QueryMetrics(ctx, &adminv1.QueryMetricsRequest{
					Params: &observabilityv1.QueryMetricsParams{
						StartTime:       start,
						EndTime:         end,
						MetricName:      requestCountMetric,
						IntervalSeconds: 60,
						Aggregation:     maxAggregation,
					},
				})
				return err
			}

			_, err := client.QueryMetrics(ctx, &observabilityv1.QueryMetricsRequest{
				Scope: &observabilityv1.Scope{WorkspaceId: scopeWorkspace(workspace), ResourceIds: resources},
				Params: &observabilityv1.QueryMetricsParams{
					StartTime:       start,
					EndTime:         end,
					MetricName:      requestCountMetric,
					IntervalSeconds: 60,
					Aggregation:     maxAggregation,
				},
			})
			return err
		},
		"ListTraces": func(ctx context.Context, client observabilityClient, workspace string, resources []string) error {
			start, end := window()
			if workspace == installationScope {
				_, err := client.admin.ListTraces(ctx, &adminv1.ListTracesRequest{
					Params: &observabilityv1.ListTracesParams{
						StartTime: start,
						EndTime:   end,
					},
				})
				return err
			}

			_, err := client.ListTraces(ctx, &observabilityv1.ListTracesRequest{
				Params: &observabilityv1.ListTracesParams{
					StartTime: start,
					EndTime:   end,
				},
				Scope: traceScope(workspace, resources),
			})
			return err
		},
		"QueryLogBuckets": func(ctx context.Context, client observabilityClient, workspace string, resources []string) error {
			start, end := window()
			if workspace == installationScope {
				_, err := client.admin.QueryLogBuckets(ctx, &adminv1.QueryLogBucketsRequest{
					Params: &observabilityv1.QueryLogBucketsParams{
						StartTime:       start,
						EndTime:         end,
						IntervalSeconds: 60,
						GroupBy:         observabilityv1.LogBucketGroup_LOG_BUCKET_GROUP_LEVEL,
					},
				})
				return err
			}

			_, err := client.QueryLogBuckets(ctx, &observabilityv1.QueryLogBucketsRequest{
				Scope: &observabilityv1.Scope{WorkspaceId: scopeWorkspace(workspace), ResourceIds: resources},
				Params: &observabilityv1.QueryLogBucketsParams{
					StartTime:       start,
					EndTime:         end,
					IntervalSeconds: 60,
					GroupBy:         observabilityv1.LogBucketGroup_LOG_BUCKET_GROUP_LEVEL,
				},
			})
			return err
		},
		"QueryTraceBuckets": func(
			ctx context.Context,
			client observabilityClient,
			workspace string,
			resources []string,
		) error {
			start, end := window()
			if workspace == installationScope {
				_, err := client.admin.QueryTraceBuckets(ctx, &adminv1.QueryTraceBucketsRequest{
					Params: &observabilityv1.QueryTraceBucketsParams{
						StartTime:       start,
						EndTime:         end,
						IntervalSeconds: 60,
					},
				})
				return err
			}

			_, err := client.QueryTraceBuckets(ctx, &observabilityv1.QueryTraceBucketsRequest{
				Params: &observabilityv1.QueryTraceBucketsParams{
					StartTime:       start,
					EndTime:         end,
					IntervalSeconds: 60,
				},
				Scope: traceScope(workspace, resources),
			})
			return err
		},
		"GetTrace": func(ctx context.Context, client observabilityClient, workspace string, resources []string) error {
			if workspace == installationScope {
				_, err := client.admin.GetTrace(ctx, &adminv1.GetTraceRequest{
					Params: &observabilityv1.GetTraceParams{
						TraceId: observabilityTestTraceID,
					},
				})
				return err
			}

			_, err := client.GetTrace(ctx, &observabilityv1.GetTraceRequest{
				Params: &observabilityv1.GetTraceParams{
					TraceId: observabilityTestTraceID,
				},
				Scope: traceScope(workspace, resources),
			})
			return err
		},
	}
}

func TestObservabilityReadsNeedWorkspaceReadOrReadOnEveryNamedResource(t *testing.T) {
	t.Parallel()
	f := newObservabilityFixture(t)
	workspace, otherWorkspace := f.workspace.String(), f.otherWorkspace.String()
	resource, otherResource := f.resource.String(), f.otherResource.String()
	system := installationScope
	// A request that passes authorization reaches the unreachable ClickHouse and fails as Internal.
	cases := []struct {
		name      string
		caller    string
		workspace string
		resources []string
		code      connect.Code
	}{
		{"no token", "", workspace, nil, connect.CodeUnauthenticated},
		{"workspace reader", workspaceReader, workspace, nil, connect.CodeInternal},
		{
			"workspace reader naming a resource",
			workspaceReader,
			workspace,
			[]string{otherResource},
			connect.CodeInternal,
		},
		{"workspace reader in another workspace", workspaceReader, otherWorkspace, nil, connect.CodePermissionDenied},
		{"organization reader", orgReader, otherWorkspace, nil, connect.CodeInternal},
		{"workspace writer", workspaceWriter, workspace, nil, connect.CodePermissionDenied},
		{"caller without scopes", stranger, workspace, nil, connect.CodePermissionDenied},
		{"unknown workspace", workspaceReader, uuid.NewString(), nil, connect.CodePermissionDenied},
		{"resource reader naming its resource", resourceReader, workspace, []string{resource}, connect.CodeInternal},
		{"resource reader naming no resource", resourceReader, workspace, nil, connect.CodePermissionDenied},
		{
			"resource reader naming another resource too",
			resourceReader, workspace, []string{resource, otherResource}, connect.CodePermissionDenied,
		},
		{"system reader in the system scope", systemReader, system, nil, connect.CodeInternal},
		{"system admin in the system scope", systemAdmin, system, nil, connect.CodeInternal},
		{"workspace reader in the system scope", workspaceReader, system, nil, connect.CodePermissionDenied},
		{"organization reader in the system scope", orgReader, system, nil, connect.CodePermissionDenied},
		{"resource reader in the system scope", resourceReader, system, nil, connect.CodePermissionDenied},
		{"caller without scopes in the system scope", stranger, system, nil, connect.CodePermissionDenied},
		{"neither workspace nor installation", systemReader, noScope, nil, connect.CodeInvalidArgument},
		{
			"system admin naming the system tenant as a workspace",
			systemAdmin, systemtenant.WorkspaceID, nil, connect.CodePermissionDenied,
		},
		{
			"system reader naming the system tenant as a workspace",
			systemReader, systemtenant.WorkspaceID, nil, connect.CodePermissionDenied,
		},
		{
			"resource reader at the cap",
			resourceReader, workspace, slices.Repeat([]string{resource}, maxResourceReadChecks), connect.CodeInternal,
		},
		{
			"resource reader over the cap",
			resourceReader, workspace, slices.Repeat([]string{resource}, maxResourceReadChecks+1),
			connect.CodePermissionDenied,
		},
	}
	client := f.client(t, unreachableClickHouse(t))
	for name, call := range readCalls() {
		for _, tc := range cases {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				err := call(callerContext(t, tc.caller), client, tc.workspace, tc.resources)
				if connect.CodeOf(err) != tc.code {
					t.Fatalf("error = %v, want %v", err, tc.code)
				}
			})
		}
	}
}

func TestRequestMetricsAuthorizesTheNamedResource(t *testing.T) {
	f := newObservabilityFixture(t)
	client := f.client(t, unreachableClickHouse(t))
	for _, tc := range []struct {
		name, caller, workspace, resource string
		code                              connect.Code
	}{
		{"workspace read grant", workspaceReader, f.workspace.String(), f.resource.String(), connect.CodeInternal},
		{"direct resource grant", resourceReader, f.workspace.String(), f.resource.String(), connect.CodeInternal},
		{"another resource", resourceReader, f.workspace.String(), f.otherResource.String(), connect.CodePermissionDenied},
		{
			"outside the selected workspace", workspaceReader, f.otherWorkspace.String(),
			f.foreignResource.String(), connect.CodePermissionDenied,
		},
		{"stranger", stranger, f.workspace.String(), f.resource.String(), connect.CodePermissionDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			end := time.Now()
			_, err := client.QueryRequestMetrics(
				callerContext(t, tc.caller),
				&observabilityv1.QueryRequestMetricsRequest{
					WorkspaceId:     tc.workspace,
					ResourceIds:     []string{tc.resource},
					EnvironmentId:   testEnvironmentIDForRequestMetrics,
					StartTime:       timestamppb.New(end.Add(-time.Minute)),
					EndTime:         timestamppb.New(end),
					IntervalSeconds: 60,
				},
			)
			if connect.CodeOf(err) != tc.code {
				t.Fatalf("error=%v, want %v", err, tc.code)
			}
		})
	}
}

const requestCountMetric = "http.server.requests"

const testEnvironmentIDForRequestMetrics = "66666666-7777-8888-9999-000000000000"

// retentionRead reads one signal from start to end.
type retentionRead func(ctx context.Context, workspace string, start, end time.Time) error

func TestObservabilityReadsStartNoEarlierThanTheSignalsRetention(t *testing.T) {
	t.Parallel()
	f := newObservabilityFixture(t)
	cfg := observabilityTestConfig
	cfg.CountLimits = limits.Defaults()
	cfg.CountLimits.LogRetentionDays, cfg.CountLimits.TraceRetentionDays, cfg.CountLimits.MetricRetentionDays = 1, 2, 3
	cfg.SystemRetentionDays = 4
	client := observabilityTestClient(
		t, NewObservabilityServer(unreachableClickHouse(t), f.authorizer, f.queries, cfg), f.callers,
	)
	environment := f.tenant.defaultEnvironment(t, f.workspace)
	workspaceOnly := []string{"request metrics", "service map"}
	reads := []struct {
		name string
		days int32
		read retentionRead
	}{
		{"logs", 1, func(ctx context.Context, workspace string, start, end time.Time) error {
			if workspace == installationScope {
				_, err := client.admin.QueryLogs(ctx, &adminv1.QueryLogsRequest{
					Params: &observabilityv1.QueryLogsParams{
						StartTime: timestamppb.New(start),
						EndTime:   timestamppb.New(end),
					},
				})
				return err
			}

			_, err := client.QueryLogs(ctx, &observabilityv1.QueryLogsRequest{
				Scope: &observabilityv1.Scope{WorkspaceId: scopeWorkspace(workspace)},
				Params: &observabilityv1.QueryLogsParams{
					StartTime: timestamppb.New(start),
					EndTime:   timestamppb.New(end),
				},
			})
			return err
		}},
		{"log buckets", 1, func(ctx context.Context, workspace string, start, end time.Time) error {
			if workspace == installationScope {
				_, err := client.admin.QueryLogBuckets(ctx, &adminv1.QueryLogBucketsRequest{
					Params: &observabilityv1.QueryLogBucketsParams{
						StartTime:       timestamppb.New(start),
						EndTime:         timestamppb.New(end),
						IntervalSeconds: 3600,
						GroupBy:         observabilityv1.LogBucketGroup_LOG_BUCKET_GROUP_LEVEL,
					},
				})
				return err
			}

			_, err := client.QueryLogBuckets(ctx, &observabilityv1.QueryLogBucketsRequest{
				Scope: &observabilityv1.Scope{WorkspaceId: scopeWorkspace(workspace)},
				Params: &observabilityv1.QueryLogBucketsParams{
					StartTime:       timestamppb.New(start),
					EndTime:         timestamppb.New(end),
					IntervalSeconds: 3600,
					GroupBy:         observabilityv1.LogBucketGroup_LOG_BUCKET_GROUP_LEVEL,
				},
			})
			return err
		}},
		{"traces", 2, func(ctx context.Context, workspace string, start, end time.Time) error {
			if workspace == installationScope {
				_, err := client.admin.ListTraces(ctx, &adminv1.ListTracesRequest{
					Params: &observabilityv1.ListTracesParams{
						StartTime: timestamppb.New(start),
						EndTime:   timestamppb.New(end),
					},
				})
				return err
			}

			_, err := client.ListTraces(ctx, &observabilityv1.ListTracesRequest{
				Params: &observabilityv1.ListTracesParams{
					StartTime: timestamppb.New(start),
					EndTime:   timestamppb.New(end),
				},
				Scope: traceScope(workspace, nil),
			})
			return err
		}},
		{"trace buckets", 2, func(ctx context.Context, workspace string, start, end time.Time) error {
			if workspace == installationScope {
				_, err := client.admin.QueryTraceBuckets(ctx, &adminv1.QueryTraceBucketsRequest{
					Params: &observabilityv1.QueryTraceBucketsParams{
						StartTime:       timestamppb.New(start),
						EndTime:         timestamppb.New(end),
						IntervalSeconds: 3600,
					},
				})
				return err
			}

			_, err := client.QueryTraceBuckets(ctx, &observabilityv1.QueryTraceBucketsRequest{
				Params: &observabilityv1.QueryTraceBucketsParams{
					StartTime:       timestamppb.New(start),
					EndTime:         timestamppb.New(end),
					IntervalSeconds: 3600,
				},
				Scope: traceScope(workspace, nil),
			})
			return err
		}},
		{"metrics", 3, func(ctx context.Context, workspace string, start, end time.Time) error {
			if workspace == installationScope {
				_, err := client.admin.QueryMetrics(ctx, &adminv1.QueryMetricsRequest{
					Params: &observabilityv1.QueryMetricsParams{
						StartTime:       timestamppb.New(start),
						EndTime:         timestamppb.New(end),
						MetricName:      requestCountMetric,
						IntervalSeconds: 3600,
						Aggregation:     "sum",
					},
				})
				return err
			}

			_, err := client.QueryMetrics(ctx, &observabilityv1.QueryMetricsRequest{
				Scope: &observabilityv1.Scope{WorkspaceId: scopeWorkspace(workspace)},
				Params: &observabilityv1.QueryMetricsParams{
					StartTime:       timestamppb.New(start),
					EndTime:         timestamppb.New(end),
					MetricName:      requestCountMetric,
					IntervalSeconds: 3600,
					Aggregation:     "sum",
				},
			})
			return err
		}},
		{"request metrics", 3, func(ctx context.Context, _ string, start, end time.Time) error {
			_, err := client.QueryRequestMetrics(ctx, &observabilityv1.QueryRequestMetricsRequest{
				WorkspaceId: f.workspace.String(), ResourceIds: []string{f.resource.String()},
				EnvironmentId: testEnvironmentIDForRequestMetrics, IntervalSeconds: 3600,
				StartTime: timestamppb.New(start), EndTime: timestamppb.New(end),
			})
			return err
		}},
		{"service map", 2, func(ctx context.Context, workspace string, start, end time.Time) error {
			_, err := client.QueryServiceMap(ctx, &observabilityv1.QueryServiceMapRequest{
				Scope:     &observabilityv1.Scope{WorkspaceId: workspace, EnvironmentId: environment.String()},
				StartTime: timestamppb.New(start), EndTime: timestamppb.New(end),
			})
			return err
		}},
	}
	scopes := []struct{ name, caller, workspace string }{
		{"in a workspace", workspaceReader, f.workspace.String()},
		{"in the installation", systemReader, installationScope},
	}
	// A read that ends before the retention answers empty without ClickHouse; one that ends inside
	// it reaches the unreachable ClickHouse and fails as Internal.
	for _, read := range reads {
		for _, scope := range scopes {
			if slices.Contains(workspaceOnly, read.name) && scope.workspace == installationScope {
				continue
			}
			days := read.days
			if scope.workspace == installationScope {
				days = cfg.SystemRetentionDays
			}
			oldest := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
			t.Run(read.name+"/"+scope.name+"/ends before the retention", func(t *testing.T) {
				err := read.read(callerContext(t, scope.caller), scope.workspace,
					oldest.Add(-2*time.Hour), oldest.Add(-time.Hour))
				if err != nil {
					t.Fatalf("error = %v, want an empty result", err)
				}
			})
			t.Run(read.name+"/"+scope.name+"/ends inside the retention", func(t *testing.T) {
				err := read.read(callerContext(t, scope.caller), scope.workspace,
					oldest.Add(-2*time.Hour), oldest.Add(time.Hour))
				if connect.CodeOf(err) != connect.CodeInternal {
					t.Fatalf("error = %v, want %v", err, connect.CodeInternal)
				}
			})
		}
	}
}
