package service

import (
	"errors"
	"testing"
	"time"

	"github.com/team-loco/loco/api/authz"
	genDb "github.com/team-loco/loco/api/gen/db"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/systemtenant"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// gatewayPathAttribute is the request path in a gateway access log record.
const gatewayPathAttribute = "path"

func TestBucketUsageReadsOnlyTheCallersBucket(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	store := newObservabilityQueryStore(t)
	server := NewObservabilityServer(store, authz.New(b.queries), b.queries, observabilityTestConfig)
	ctx := b.as(t, genDb.ScopeRead)
	start := time.Now().Add(-time.Minute).Truncate(time.Minute)
	gateway := map[string]string{
		retentionAttribute: "1", testTelemetryRegionAttribute: testRegion, "loco.platform.component": "loco-gateway",
	}
	host := b.name + "." + testBucketS3Domain
	for _, authority := range []string{host, host, "unrelated." + testBucketS3Domain} {
		logs := map[string]string{
			gatewayPathAttribute: "/a.png",
			"duration":           "12",
			"response_code":      "200",
			"authority":          authority,
		}
		if err := store.Conn().Exec(t.Context(),
			"INSERT INTO otel_logs (Timestamp,ResourceAttributes,LogAttributes) VALUES (?,?,?)", start, gateway, logs,
		); err != nil {
			t.Fatal(err)
		}
	}
	system := map[string]string{
		workspaceAttribute:           systemtenant.WorkspaceID,
		retentionAttribute:           "1",
		testTelemetryRegionAttribute: testRegion,
	}
	metric := chClient.BucketUsageMetrics[0]
	for name, value := range map[string]float64{b.name: 7, "unrelated": 100} {
		if err := store.Conn().Exec(t.Context(),
			"INSERT INTO otel_metrics_gauge (ResourceAttributes,Attributes,MetricName,TimeUnix,Value) VALUES (?,?,?,?,?)",
			system, map[string]string{chClient.BucketAttribute: name}, metric, start, value,
		); err != nil {
			t.Fatal(err)
		}
	}

	requests, err := server.QueryRequestMetrics(ctx, &observabilityv1.QueryRequestMetricsRequest{
		WorkspaceId: b.workspaceID(t).
			String(),
		EnvironmentId:   b.envID.String(),
		ResourceIds:     []string{b.bucketID.String()},
		StartTime:       timestamppb.New(start),
		EndTime:         timestamppb.New(start.Add(time.Minute)),
		IntervalSeconds: 60,
		CombinePaths:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(requests.GetBuckets()) != 1 || requests.GetBuckets()[0].GetRequests() != 2 ||
		requests.GetBuckets()[0].GetResourceId() != b.bucketID.String() {
		t.Fatalf("bucket requests = %v, want the 2 its host got", requests.GetBuckets())
	}

	query := func(resource string) (*observabilityv1.QueryMetricsResponse, error) {
		return server.QueryMetrics(ctx, &observabilityv1.QueryMetricsRequest{
			Scope: &observabilityv1.Scope{
				WorkspaceId: b.workspaceID(t).
					String(),
				EnvironmentId: b.envID.String(),
				ResourceIds:   []string{resource},
			},
			Params: &observabilityv1.QueryMetricsParams{
				StartTime: timestamppb.New(start), EndTime: timestamppb.New(start.Add(time.Minute)),
				MetricName: metric, IntervalSeconds: 60, Aggregation: "max",
			},
		})
	}
	usage, err := query(b.bucketID.String())
	if err != nil {
		t.Fatal(err)
	}
	series := usage.GetSeries()
	if len(series) != 1 || series[0].GetResourceId() != b.bucketID.String() ||
		series[0].GetPoints()[0].GetValue() != 7 {
		t.Fatalf("bucket usage = %v, want its own gauge, 7", series)
	}
	if _, err = query(b.resourceID.String()); !errors.Is(err, errBucketUsageShape) {
		t.Fatalf("bucket usage of a service: %v, want %v", err, errBucketUsageShape)
	}
}
