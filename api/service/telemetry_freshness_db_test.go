package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	"github.com/team-loco/loco/internal/capacitymetrics"
	"github.com/team-loco/loco/internal/systemtenant"
)

func TestTelemetryFreshnessJoinsRegisteredClustersToTheirNewestTelemetry(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newTestClickHouse(t)
	cfg := testAgentConfig()
	server := NewClusterAdminServer(
		f.pool, f.queries, cfg.JoinTokenTTL, cfg.JoinTokenMaxTTL, testHeartbeatInterval, client,
	)
	if _, err := f.pool.Exec(
		t.Context(),
		"UPDATE clusters SET removed_at = now() WHERE id = $1",
		f.otherCluster,
	); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	cluster, removed, unregistered := f.clusterID.String(), f.otherCluster.String(), uuid.NewString()
	const interval = "60s"
	rows := []struct {
		cluster, interval string
		at                time.Time
	}{
		{cluster, interval, now.Add(-10 * time.Minute)},
		{cluster, interval, now.Add(-time.Minute)},
		{cluster, "", now.Add(time.Hour)},
		{systemtenant.ControlPlaneClusterID, interval, now.Add(-10 * time.Minute)},
		{removed, interval, now},
		{unregistered, interval, now},
	}
	batch, err := client.Conn().PrepareBatch(t.Context(),
		"INSERT INTO otel_metrics_gauge (ResourceAttributes, MetricName, TimeUnix, Value)")
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range rows {
		attrs := map[string]string{
			workspaceAttribute:       systemtenant.WorkspaceID,
			retentionAttribute:       "1",
			syncClusterIDAttr:        r.cluster,
			"k8s.node.name":          "node",
			capacitymetrics.Interval: r.interval,
		}
		metric := []string{"k8s.node.cpu.usage", "k8s.node.memory.usage"}[i%2]
		if err = batch.Append(attrs, metric, r.at, 1.0); err != nil {
			t.Fatal(err)
		}
	}
	if err = batch.Send(); err != nil {
		t.Fatal(err)
	}

	response, err := server.ListTelemetryFreshness(systemAdminContext(t), &clusterv1.ListTelemetryFreshnessRequest{})
	if err != nil {
		t.Fatal(err)
	}
	clusters := map[string]*clusterv1.ClusterFreshness{}
	for _, c := range response.GetClusters() {
		clusters[c.GetClusterId()] = c
	}
	if len(clusters) != 2 {
		t.Fatalf("clusters = %v, want only the control plane and the registered cluster not removed", response)
	}
	registered := clusters[cluster]
	if got := registered.GetLastReceivedAt().AsTime(); !got.Equal(now.Add(-time.Minute)) || registered.GetStale() {
		t.Fatalf(
			"cluster = %v, want its newest metric not in the future at %v, fresh",
			registered,
			now.Add(-time.Minute),
		)
	}
	controlPlane := clusters[systemtenant.ControlPlaneClusterID]
	if !controlPlane.GetLastReceivedAt().AsTime().Equal(now.Add(-10*time.Minute)) || !controlPlane.GetStale() {
		t.Fatalf("control plane = %v, want its metric ten intervals old, stale", controlPlane)
	}

	one, err := server.ListTelemetryFreshness(systemAdminContext(t), &clusterv1.ListTelemetryFreshnessRequest{
		ClusterId: cluster,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(one.GetClusters()) != 1 || !proto.Equal(one.GetClusters()[0], registered) {
		t.Fatalf("one cluster = %v, want only the list's row %v", one, registered)
	}
}
