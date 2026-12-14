package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/team-loco/loco/api/authz"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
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
	start  time.Time
}

func newBucketUsage(t *testing.T) *bucketUsage {
	t.Helper()
	b := newBucketFixture(t)
	store := newObservabilityQueryStore(t)
	u := &bucketUsage{
		bucketFixture: b,
		server:        NewObservabilityServer(store, authz.New(b.queries), b.queries, observabilityTestConfig),
		start:         time.Now().Add(-time.Minute).Truncate(time.Minute),
	}
	// The gateway's shared S3 route writes records with no workspace and the bucket's name as resource.
	for _, name := range []string{b.name, b.name, "unrelated"} {
		gateway := map[string]string{
			resourceAttribute: name, retentionAttribute: "1", testTelemetryRegionAttribute: testRegion,
			"loco.platform.component": "loco-gateway",
		}
		logs := map[string]string{gatewayPathAttribute: "/a.png", "duration": "12", "response_code": "200"}
		if err := store.Conn().Exec(t.Context(),
			"INSERT INTO otel_logs (Timestamp,ResourceAttributes,LogAttributes) VALUES (?,?,?)", u.start, gateway, logs,
		); err != nil {
			t.Fatal(err)
		}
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
