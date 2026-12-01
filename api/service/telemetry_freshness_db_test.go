package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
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
	now := time.Now().UTC().Truncate(time.Millisecond)
	cluster := f.clusterID.String()
	unregistered := uuid.NewString()
	const (
		nodeCollector = "node-collector"
		queueSize     = "otelcol_exporter_queue_size"
		podA          = "node-collector-a"
	)
	type row struct {
		cluster, component, pod, metric string
		at                              time.Time
	}
	rows := []row{
		{cluster, nodeCollector, podA, queueSize, now.Add(-10 * time.Minute)},
		{cluster, nodeCollector, "node-collector-b", queueSize, now.Add(-2 * time.Minute)},
		{cluster, "", "", "k8s.node.cpu.usage", now.Add(-time.Minute)},
		{cluster, nodeCollector, podA, queueSize, now.Add(-3 * time.Hour)},
		{unregistered, nodeCollector, "gone", queueSize, now},
	}
	batch, err := client.Conn().PrepareBatch(t.Context(),
		"INSERT INTO otel_metrics_gauge (ResourceAttributes, ServiceName, MetricName, TimeUnix, Value)")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		attrs := map[string]string{
			workspaceAttribute: systemtenant.WorkspaceID,
			retentionAttribute: "1",
			syncClusterIDAttr:  r.cluster,
			"k8s.pod.name":     r.pod,
		}
		if err = batch.Append(attrs, r.component, r.metric, r.at, 1.0); err != nil {
			t.Fatal(err)
		}
	}
	if err = batch.Send(); err != nil {
		t.Fatal(err)
	}

	response, err := server.ListTelemetryFreshness(systemAdminContext(t), &clusterv1.ListTelemetryFreshnessRequest{
		StartTime: timestamppb.New(now.Add(-time.Hour)),
		EndTime:   timestamppb.New(now),
	})
	if err != nil {
		t.Fatal(err)
	}
	clusters := map[string]*clusterv1.ClusterFreshness{}
	for _, c := range response.GetClusters() {
		clusters[c.GetClusterId()] = c
	}
	if _, ok := clusters[unregistered]; ok {
		t.Fatalf("listed a cluster that is not registered: %v", response)
	}
	controlPlane, ok := clusters[systemtenant.ControlPlaneClusterID]
	if !ok || controlPlane.GetLastReceivedAt() != nil {
		t.Fatalf("control plane = %v, want listed with nothing received", controlPlane)
	}
	registered := clusters[cluster]
	if got := registered.GetLastReceivedAt().AsTime(); !got.Equal(now.Add(-time.Minute)) {
		t.Fatalf("cluster last received %v, want its newest metric at %v", got, now.Add(-time.Minute))
	}
	want := map[string]time.Time{
		podA:               now.Add(-10 * time.Minute),
		"node-collector-b": now.Add(-2 * time.Minute),
	}
	if len(registered.GetCollectors()) != len(want) {
		t.Fatalf("collectors = %v, want %v", registered.GetCollectors(), want)
	}
	for _, collector := range registered.GetCollectors() {
		newest := want[collector.GetPod()]
		if collector.GetComponent() != nodeCollector || !collector.GetLastReceivedAt().AsTime().Equal(newest) {
			t.Fatalf("collector %v, want the newest in range of %v", collector, want)
		}
	}
}
