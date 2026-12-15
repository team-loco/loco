package service

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/team-loco/loco/api/authz"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/systemtenant"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// gatewayPathAttribute is the request path in a gateway access log record.
const gatewayPathAttribute = "path"

// bucketUsage is a bucket fixture with gateway records and usage gauges for its bucket and another.
type bucketUsage struct {
	*bucketFixture
	server *ObservabilityServer
	store  *chClient.Client
	start  time.Time
}

func newBucketUsage(t *testing.T) *bucketUsage {
	t.Helper()
	b := newBucketFixture(t)
	store := newObservabilityQueryStore(t)
	u := &bucketUsage{
		bucketFixture: b,
		server:        NewObservabilityServer(store, authz.New(b.queries), b.queries, observabilityTestConfig),
		store:         store,
		start:         time.Now().Add(-time.Minute).Truncate(time.Minute),
	}
	for _, name := range []string{b.name, b.name, "unrelated"} {
		u.gatewayLog(t, name)
	}
	system := map[string]string{
		workspaceAttribute: systemtenant.WorkspaceID, retentionAttribute: "1", testTelemetryRegionAttribute: testRegion,
	}
	for name, value := range map[string]float64{b.name: 7, "unrelated": 100} {
		if err := store.Conn().Exec(t.Context(),
			"INSERT INTO otel_metrics_gauge (ResourceAttributes,Attributes,MetricName,TimeUnix,Value) VALUES (?,?,?,?,?)",
			system, map[string]string{chClient.BucketAttribute: name}, chClient.BucketUsageMetrics[0], u.start, value,
		); err != nil {
			t.Fatal(err)
		}
	}
	return u
}

// gatewayLog records one request the gateway's shared S3 route served, which it files with no
// workspace and the bucket's name as resource.
func (u *bucketUsage) gatewayLog(t *testing.T, name string) {
	t.Helper()
	gateway := map[string]string{
		resourceAttribute: name, retentionAttribute: "1", testTelemetryRegionAttribute: testRegion,
		"loco.platform.component": "loco-gateway",
	}
	logs := map[string]string{gatewayPathAttribute: "/a.png", "duration": "12", "response_code": "200"}
	if err := u.store.Conn().Exec(t.Context(),
		"INSERT INTO otel_logs (Timestamp,ResourceAttributes,LogAttributes) VALUES (?,?,?)", u.start, gateway, logs,
	); err != nil {
		t.Fatal(err)
	}
}

func (u *bucketUsage) requests(
	ctx context.Context, workspaceID uuid.UUID, resource string,
) (*observabilityv1.QueryRequestMetricsResponse, error) {
	return u.server.QueryRequestMetrics(ctx, &observabilityv1.QueryRequestMetricsRequest{
		WorkspaceId: workspaceID.String(), EnvironmentId: u.envID.String(), ResourceIds: []string{resource},
		StartTime: timestamppb.New(u.start), EndTime: timestamppb.New(u.start.Add(time.Minute)), IntervalSeconds: 60,
		CombinePaths: true,
	})
}

func (u *bucketUsage) gauges(
	ctx context.Context, workspaceID uuid.UUID, resource string,
) (*observabilityv1.QueryMetricsResponse, error) {
	return u.server.QueryMetrics(ctx, &observabilityv1.QueryMetricsRequest{
		Scope: &observabilityv1.Scope{
			WorkspaceId: workspaceID.String(), EnvironmentId: u.envID.String(), ResourceIds: []string{resource},
		},
		Params: &observabilityv1.QueryMetricsParams{
			StartTime: timestamppb.New(u.start), EndTime: timestamppb.New(u.start.Add(time.Minute)),
			MetricName: chClient.BucketUsageMetrics[0], IntervalSeconds: 60, Aggregation: "max",
		},
	})
}

func TestBucketUsageReadsOnlyTheCallersBucket(t *testing.T) {
	t.Parallel()
	u := newBucketUsage(t)
	ctx, workspace := u.as(t, genDb.ScopeRead), u.workspaceID(t)

	requests, err := u.requests(ctx, workspace, u.bucketID.String())
	if err != nil {
		t.Fatal(err)
	}
	if len(requests.GetBuckets()) != 1 || requests.GetBuckets()[0].GetRequests() != 2 ||
		requests.GetBuckets()[0].GetResourceId() != u.bucketID.String() {
		t.Fatalf("bucket requests = %v, want its own 2 under its resource ID", requests.GetBuckets())
	}
	usage, err := u.gauges(ctx, workspace, u.bucketID.String())
	if err != nil {
		t.Fatal(err)
	}
	series := usage.GetSeries()
	if len(series) != 1 || series[0].GetResourceId() != u.bucketID.String() ||
		series[0].GetPoints()[0].GetValue() != 7 {
		t.Fatalf("bucket usage = %v, want its own gauge, 7", series)
	}
	if _, err = u.gauges(ctx, workspace, u.resourceID.String()); !errors.Is(err, errBucketUsageShape) {
		t.Fatalf("bucket usage of a service: %v, want %v", err, errBucketUsageShape)
	}
}

func TestBucketUsageOfAnotherWorkspaceReadsNothing(t *testing.T) {
	t.Parallel()
	u := newBucketUsage(t)
	other := u.tenant.workspace(t, "intruder")
	intruder := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		UserID: u.userID,
		Scopes: []genDb.EntityScope{
			{EntityType: genDb.EntityTypeWorkspace, EntityID: other, Scope: genDb.ScopeRead},
		},
		ActorType: genDb.DeploymentActorTypeUser,
		Method:    genDb.DeploymentMethodWeb,
	})

	requests, err := u.requests(intruder, other, u.bucketID.String())
	if err != nil {
		t.Fatalf("another workspace's bucket requests: %v, want an empty answer", err)
	}
	if len(requests.GetBuckets()) != 0 {
		t.Fatalf("another workspace's bucket requests = %v, want none", requests.GetBuckets())
	}
	if _, err = u.gauges(intruder, other, u.bucketID.String()); !errors.Is(err, errBucketUsageShape) {
		t.Fatalf("another workspace's bucket usage: %v, want %v", err, errBucketUsageShape)
	}
}

func (u *bucketUsage) logs(ctx context.Context, workspaceID uuid.UUID) (*observabilityv1.QueryLogsResponse, error) {
	return u.logsIn(ctx, workspaceID, u.envID.String())
}

// logsIn reads the bucket's log lines in environmentID, or in every environment when it is empty.
func (u *bucketUsage) logsIn(
	ctx context.Context, workspaceID uuid.UUID, environmentID string,
) (*observabilityv1.QueryLogsResponse, error) {
	return u.server.QueryLogs(ctx, &observabilityv1.QueryLogsRequest{
		Scope: &observabilityv1.Scope{
			WorkspaceId:   workspaceID.String(),
			EnvironmentId: environmentID,
			ResourceIds:   []string{u.bucketID.String()},
		},
		Params: &observabilityv1.QueryLogsParams{
			StartTime: timestamppb.New(u.start), EndTime: timestamppb.New(u.start.Add(time.Minute)), PageSize: 10,
		},
	})
}

// tail returns the first log lines a tail of the bucket sends.
func (u *bucketUsage) tail(t *testing.T, ctx context.Context, workspaceID uuid.UUID) []*observabilityv1.LogEntry {
	t.Helper()
	return u.tailScope(t, ctx, &observabilityv1.Scope{
		WorkspaceId: workspaceID.String(), EnvironmentId: u.envID.String(), ResourceIds: []string{u.bucketID.String()},
	})
}

// tailScope returns the first log lines a tail of scope sends.
func (u *bucketUsage) tailScope(
	t *testing.T, ctx context.Context, scope *observabilityv1.Scope,
) []*observabilityv1.LogEntry {
	t.Helper()
	query, err := u.server.logQuery(ctx, scope, "")
	if err != nil {
		t.Fatalf("tail query: %v", err)
	}
	query.Limit = tailPageSize
	cursor := chClient.NewTailCursor(chClient.TailLogs, u.start)
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var entries []*observabilityv1.LogEntry
	poll := func(ctx context.Context) (int, error) {
		return u.server.pollTailLogs(ctx, query, cursor, func(response *observabilityv1.TailLogsResponse) error {
			entries = append(entries, response.GetEntries()...)
			if len(entries) >= 2 {
				cancel()
			}
			return nil
		})
	}
	if err = tailLoop(ctx, poll, func() error { return nil }); err != nil {
		t.Fatalf("tail: %v", err)
	}
	return entries
}

func TestBucketLogsReadAndTailOnlyTheCallersBucket(t *testing.T) {
	t.Parallel()
	u := newBucketUsage(t)
	logs, err := u.logs(u.as(t, genDb.ScopeRead), u.workspaceID(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(logs.GetEntries()) != 2 {
		t.Fatalf("bucket logs = %v, want its own 2 lines", logs.GetEntries())
	}
	for _, entry := range logs.GetEntries() {
		if entry.GetResourceId() != u.bucketID.String() {
			t.Fatalf("log line of resource %q, want the bucket %s", entry.GetResourceId(), u.bucketID)
		}
	}
	if tailed := u.tail(t, u.as(t, genDb.ScopeRead), u.workspaceID(t)); len(tailed) != 2 ||
		tailed[0].GetResourceId() != u.bucketID.String() {
		t.Fatalf("tailed bucket lines = %v, want its own 2", tailed)
	}

	other := u.tenant.workspace(t, "intruder")
	intruder := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		UserID: u.userID,
		Scopes: []genDb.EntityScope{
			{EntityType: genDb.EntityTypeWorkspace, EntityID: other, Scope: genDb.ScopeRead},
		},
		ActorType: genDb.DeploymentActorTypeUser,
		Method:    genDb.DeploymentMethodWeb,
	})
	logs, err = u.logs(intruder, other)
	if err != nil {
		t.Fatalf("another workspace's bucket logs: %v, want an empty answer", err)
	}
	if len(logs.GetEntries()) != 0 {
		t.Fatalf("another workspace's bucket logs = %v, want none", logs.GetEntries())
	}
	if tailed := u.tail(t, intruder, other); len(tailed) != 0 {
		t.Fatalf("another workspace's tailed bucket lines = %v, want none", tailed)
	}
}

func TestBucketLogsWithoutAnEnvironmentReadEveryEnvironment(t *testing.T) {
	t.Parallel()
	u := newBucketUsage(t)
	logs, err := u.logsIn(u.as(t, genDb.ScopeRead), u.workspaceID(t), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(logs.GetEntries()) != 2 || logs.GetEntries()[0].GetResourceId() != u.bucketID.String() {
		t.Fatalf("bucket logs in every environment = %v, want its own 2 lines", logs.GetEntries())
	}
	other := u.tenant.workspace(t, "intruder")
	intruder := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		UserID: u.userID,
		Scopes: []genDb.EntityScope{
			{EntityType: genDb.EntityTypeWorkspace, EntityID: other, Scope: genDb.ScopeRead},
		},
		ActorType: genDb.DeploymentActorTypeUser,
		Method:    genDb.DeploymentMethodWeb,
	})
	logs, err = u.logsIn(intruder, other, "")
	if err != nil {
		t.Fatalf("another workspace's bucket logs in every environment: %v, want an empty answer", err)
	}
	if len(logs.GetEntries()) != 0 {
		t.Fatalf("another workspace's bucket logs in every environment = %v, want none", logs.GetEntries())
	}
}

func TestWorkspaceWideReadsIncludeBucketRecords(t *testing.T) {
	t.Parallel()
	u := newBucketUsage(t)
	ctx, workspace := u.as(t, genDb.ScopeRead), u.workspaceID(t)
	scope := &observabilityv1.Scope{WorkspaceId: workspace.String(), EnvironmentId: u.envID.String()}
	logs, err := u.server.QueryLogs(ctx, &observabilityv1.QueryLogsRequest{
		Scope: scope,
		Params: &observabilityv1.QueryLogsParams{
			StartTime: timestamppb.New(u.start), EndTime: timestamppb.New(u.start.Add(time.Minute)), PageSize: 10,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(logs.GetEntries()) != 2 || logs.GetEntries()[0].GetResourceId() != u.bucketID.String() {
		t.Fatalf("workspace logs = %v, want the bucket's 2 lines", logs.GetEntries())
	}
	if tailed := u.tailScope(t, ctx, scope); len(tailed) != 2 || tailed[0].GetResourceId() != u.bucketID.String() {
		t.Fatalf("tailed workspace lines = %v, want the bucket's 2", tailed)
	}
	histogram, err := u.server.QueryLogBuckets(ctx, &observabilityv1.QueryLogBucketsRequest{
		Scope: scope,
		Params: &observabilityv1.QueryLogBucketsParams{
			StartTime: timestamppb.New(u.start), EndTime: timestamppb.New(u.start.Add(time.Minute)),
			IntervalSeconds: 60, GroupBy: observabilityv1.LogBucketGroup_LOG_BUCKET_GROUP_RESOURCE,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	counts := histogram.GetBuckets()
	if len(counts) != 1 || counts[0].GetCount() != 2 || counts[0].GetResourceId() != u.bucketID.String() {
		t.Fatalf("workspace log counts = %v, want the bucket's 2 lines", counts)
	}
	requests, err := u.server.QueryRequestMetrics(ctx, &observabilityv1.QueryRequestMetricsRequest{
		WorkspaceId: workspace.String(), EnvironmentId: u.envID.String(),
		StartTime: timestamppb.New(u.start), EndTime: timestamppb.New(u.start.Add(time.Minute)), IntervalSeconds: 60,
		CombinePaths: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(requests.GetBuckets()) != 1 || requests.GetBuckets()[0].GetResourceId() != u.bucketID.String() {
		t.Fatalf("workspace requests = %v, want the bucket's under its resource ID", requests.GetBuckets())
	}

	other := u.tenant.workspace(t, "intruder")
	intruder := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		UserID: u.userID,
		Scopes: []genDb.EntityScope{
			{EntityType: genDb.EntityTypeWorkspace, EntityID: other, Scope: genDb.ScopeRead},
		},
		ActorType: genDb.DeploymentActorTypeUser,
		Method:    genDb.DeploymentMethodWeb,
	})
	logs, err = u.server.QueryLogs(intruder, &observabilityv1.QueryLogsRequest{
		Scope: &observabilityv1.Scope{WorkspaceId: other.String()},
		Params: &observabilityv1.QueryLogsParams{
			StartTime: timestamppb.New(u.start), EndTime: timestamppb.New(u.start.Add(time.Minute)), PageSize: 10,
		},
	})
	if err != nil || len(logs.GetEntries()) != 0 {
		t.Fatalf("another workspace's logs = %v (%v), want none", logs.GetEntries(), err)
	}
}

func TestUnfilteredReadsKeepEachEnvironmentsBuckets(t *testing.T) {
	t.Parallel()
	u := newBucketUsage(t)
	staging := u.addStagingEnvironment(t)
	created, err := u.resources.CreateResource(u.as(t, genDb.ScopeWrite), &resourcev1.CreateResourceRequest{
		WorkspaceId: u.workspaceID(t).String(), Name: "archive", Type: resourcev1.ResourceType_RESOURCE_TYPE_BUCKET,
		EnvironmentId: staging.String(),
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Bucket{
			Bucket: &deploymentv1.BucketSpec{Region: testRegion},
		}},
	})
	if err != nil {
		t.Fatalf("create the staging bucket: %v", err)
	}
	archive := uuid.MustParse(created.GetResourceId())
	bucket, err := u.queries.GetBucket(t.Context(), genDb.GetBucketParams{ResourceID: archive, EnvironmentID: staging})
	if err != nil {
		t.Fatal(err)
	}
	u.gatewayLog(t, bucket.BucketName)

	counts := func(environmentID string) map[string]uint64 {
		t.Helper()
		histogram, err := u.server.QueryLogBuckets(u.as(t, genDb.ScopeRead), &observabilityv1.QueryLogBucketsRequest{
			Scope: &observabilityv1.Scope{WorkspaceId: u.workspaceID(t).String(), EnvironmentId: environmentID},
			Params: &observabilityv1.QueryLogBucketsParams{
				StartTime: timestamppb.New(u.start), EndTime: timestamppb.New(u.start.Add(time.Minute)),
				IntervalSeconds: 60, GroupBy: observabilityv1.LogBucketGroup_LOG_BUCKET_GROUP_RESOURCE,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		lines := map[string]uint64{}
		for _, bucket := range histogram.GetBuckets() {
			lines[bucket.GetResourceId()] += bucket.GetCount()
		}
		return lines
	}
	production := map[string]uint64{u.bucketID.String(): 2}
	if got := counts(u.envID.String()); !maps.Equal(got, production) {
		t.Fatalf("production log lines by resource = %v, want only its bucket's %v", got, production)
	}
	every := map[string]uint64{u.bucketID.String(): 2, archive.String(): 1}
	if got := counts(""); !maps.Equal(got, every) {
		t.Fatalf("workspace log lines by resource = %v, want both environments' buckets %v", got, every)
	}
}
