package service

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/pkg/capacity"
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
			nodeAttribute:            "node",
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

func TestCollectorFreshnessNamesStaleCollectorsAndNodesMissingOne(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newTestClickHouse(t)
	cfg := testAgentConfig()
	server := NewClusterAdminServer(
		f.pool, f.queries, cfg.JoinTokenTTL, cfg.JoinTokenMaxTTL, testHeartbeatInterval, client,
	)
	now := time.Now().UTC()
	nodes := make([]capacity.Node, 0, 15)
	for i := range 14 {
		nodes = append(nodes, capacity.Node{
			Name: fmt.Sprintf("node-%02d", i+1), Platform: testPlatform, ReadySince: now.Add(-time.Hour),
		})
	}
	nodes = append(nodes, capacity.Node{Name: "node-joining", Platform: testPlatform, ReadySince: now})
	listed, err := json.Marshal(nodes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.pool.Exec(t.Context(), `
INSERT INTO cluster_heartbeats (cluster_id, last_heartbeat, health_status, capacity_reported_at, capacity_nodes)
VALUES ($1, now(), 'healthy', now(), $2)
ON CONFLICT (cluster_id) DO UPDATE SET capacity_nodes = EXCLUDED.capacity_nodes`, f.clusterID, listed); err != nil {
		t.Fatal(err)
	}
	cluster, slow := f.clusterID.String(), f.otherCluster.String()
	const node, workload, fast, shared = "node-collector", "workload-collector", "60s", "node-05"
	rows := []struct {
		cluster, interval, service, pod, node string
		at                                    time.Time
	}{
		{cluster, fast, node, "node-collector-a", "node-01", now.Add(-time.Minute)},
		{cluster, fast, node, "node-collector-b", "node-02", now.Add(-5 * time.Minute)},
		{cluster, fast, node, "node-collector-old", "node-03", now.Add(-5 * time.Minute)},
		{cluster, fast, node, "node-collector-new", "node-03", now.Add(-time.Minute)},
		{cluster, fast, node, "node-collector-gone", "node-04", now.Add(-20 * time.Minute)},
		{cluster, fast, node, "node-collector-removed", "node-99", now.Add(-5 * time.Minute)},
		{cluster, fast, "cluster-collector", "cluster-collector-0", "node-01", now.Add(-5 * time.Minute)},
		{cluster, fast, workload, "workload-collector-0", shared, now.Add(-time.Minute)},
		{cluster, fast, workload, "workload-collector-1", shared, now.Add(-5 * time.Minute)},
		{cluster, fast, workload, "workload-collector-2", shared, now.Add(time.Hour)},
		{slow, "300s", node, "node-collector-slow", "slow-01", now.Add(-10 * time.Minute)},
		{systemtenant.ControlPlaneClusterID, fast, node, "node-collector-cp", "cp-1", now.Add(-time.Minute)},
	}
	batch, err := client.Conn().PrepareBatch(t.Context(),
		"INSERT INTO otel_metrics_gauge (ResourceAttributes, ServiceName, MetricName, TimeUnix, Value)")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		attrs := map[string]string{
			workspaceAttribute:       systemtenant.WorkspaceID,
			retentionAttribute:       "1",
			syncClusterIDAttr:        r.cluster,
			nodeAttribute:            r.node,
			"k8s.pod.name":           r.pod,
			capacitymetrics.Interval: r.interval,
		}
		if err = batch.Append(attrs, r.service, "otelcol_exporter_queue_size", r.at, 0.0); err != nil {
			t.Fatal(err)
		}
	}
	if err = batch.Send(); err != nil {
		t.Fatal(err)
	}

	response, err := server.ListCollectorFreshness(systemAdminContext(t), &clusterv1.ListCollectorFreshnessRequest{})
	if err != nil {
		t.Fatal(err)
	}
	clusters := map[string]*clusterv1.CollectorFreshness{}
	for _, c := range response.GetClusters() {
		clusters[c.GetClusterId()] = c
	}
	want := &clusterv1.CollectorFreshness{
		ClusterId:           cluster,
		CollectorsReporting: 3,
		StaleCollectorCount: 3,
		StaleCollectors:     []string{"cluster-collector-0", "node-collector-b", "workload-collector-1"},
		MissingNodeCount:    11,
		MissingNodes: []string{
			"node-04", "node-05", "node-06", "node-07", "node-08",
			"node-09", "node-10", "node-11", "node-12", "node-13",
		},
	}
	if !proto.Equal(clusters[cluster], want) {
		t.Fatalf("cluster = %v, want %v", clusters[cluster], want)
	}
	if got := clusters[slow]; got.GetCollectorsReporting() != 1 || got.GetStaleCollectorCount() != 0 {
		t.Fatalf("cluster of 300s interval = %v, want its collector reporting within three of its intervals", got)
	}
	controlPlane := clusters[systemtenant.ControlPlaneClusterID]
	if controlPlane.GetCollectorsReporting() != 1 || controlPlane.GetMissingNodeCount() != 0 {
		t.Fatalf("control plane = %v, want its one collector reporting and no node list to compare", controlPlane)
	}
}
