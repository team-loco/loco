package alerts

import (
	"testing"
	"time"

	"github.com/google/uuid"

	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/clickhouse/clickhousetest"
	"github.com/team-loco/loco/internal/clickhouse/migrations"
	"github.com/team-loco/loco/internal/systemtenant"
)

const (
	testConns   = 2
	testTimeout = 10 * time.Second
)

// withClickHouse gives the fixture's evaluator a migrated ClickHouse database.
func withClickHouse(t *testing.T, f *fixture) *Evaluator {
	t.Helper()
	db := clickhousetest.New(t, "loco_alerts_")
	if err := migrations.Up(t.Context(), migrations.Config{DSN: db.DSN, Database: db.Name}); err != nil {
		t.Fatal(err)
	}
	client, err := chClient.NewClient(db.DSN, db.Name, testConns, testTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	e := f.evaluator()
	e.clickhouse = client
	return e
}

// registerClusters registers n clusters and returns their IDs.
func registerClusters(t *testing.T, f *fixture, n int) []string {
	t.Helper()
	ids := make([]string, n)
	for i := range ids {
		var id uuid.UUID
		if err := f.pool.QueryRow(t.Context(), `INSERT INTO clusters
			(platforms, name, region, provider, is_active, is_default)
			VALUES (ARRAY['linux/amd64'], $1, 'us-ca-1', 'kind', true, false) RETURNING id`,
			"cluster-"+uuid.NewString()[:8]).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[i] = id.String()
	}
	return ids
}

// reportTelemetry stores a system node gauge from each cluster at the given time, collected every minute.
func reportTelemetry(t *testing.T, e *Evaluator, at time.Time, clusters ...string) {
	t.Helper()
	for _, cluster := range clusters {
		attrs := map[string]string{
			"loco.workspace.id":        systemtenant.WorkspaceID,
			"loco.retention.days":      "1",
			"loco.cluster.id":          cluster,
			"k8s.node.name":            "node",
			"loco.collection.interval": "60s",
		}
		if err := e.clickhouse.Conn().Exec(t.Context(),
			"INSERT INTO otel_metrics_gauge (ResourceAttributes, MetricName, TimeUnix, Value) VALUES (?, ?, ?, 1)",
			attrs, "k8s.node.cpu.usage", at); err != nil {
			t.Fatal(err)
		}
	}
}

func (e *Evaluator) staleSamples(t *testing.T, now time.Time) []sample {
	t.Helper()
	clusters, err := e.clusterNames(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	samples, err := e.telemetryStale(t.Context(), evaluation{now: now, clusters: clusters})
	if err != nil {
		t.Fatal(err)
	}
	return samples
}

func TestTelemetryStaleNamesEachClusterThatStoppedReporting(t *testing.T) {
	f := newFixture(t)
	e := withClickHouse(t, f)
	now := time.Now().UTC().Truncate(time.Second)
	clusters := registerClusters(t, f, 2)
	reportTelemetry(t, e, now.Add(-10*time.Minute), clusters[0])
	reportTelemetry(t, e, now.Add(-time.Minute), clusters[1], systemtenant.ControlPlaneClusterID)

	samples := e.staleSamples(t, now)
	if len(samples) != 1 || samples[0].labels[labelCluster] != clusters[0] {
		t.Fatalf("samples = %+v, want only cluster %s", samples, clusters[0])
	}
}

func TestTelemetryStaleFiresOnceWhenManyClustersStopReporting(t *testing.T) {
	f := newFixture(t)
	e := withClickHouse(t, f)
	now := time.Now().UTC().Truncate(time.Second)
	clusters := registerClusters(t, f, staleFleet+1)
	reportTelemetry(t, e, now.Add(-10*time.Minute), clusters...)
	reportTelemetry(t, e, now.Add(-time.Minute), systemtenant.ControlPlaneClusterID)

	samples := e.staleSamples(t, now)
	if len(samples) != 1 || len(samples[0].labels) != 0 || samples[0].value != staleFleet+1 {
		t.Fatalf("samples = %+v, want one fleet-wide sample counting %d clusters", samples, staleFleet+1)
	}
}
