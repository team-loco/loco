package storemetrics

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/clickhouse/clickhousetest"
	"github.com/team-loco/loco/internal/clickhouse/migrations"
)

const (
	testConns   = 2
	testTimeout = 10 * time.Second
	// unknownTable is ClickHouse's exception for a table that does not exist.
	unknownTable = 60
)

// run runs a collector on queries and clickhouse and returns its error and the metrics it exported by name.
func run(t *testing.T, queries genDb.Querier, clickhouse *chClient.Client) (map[string]metricdata.Metrics, error) {
	t.Helper()
	exported := map[string]metricdata.Metrics{}
	err := New(queries, clickhouse, func(_ context.Context, metrics []metricdata.Metrics) error {
		for _, m := range metrics {
			exported[m.Name] = m
		}
		return nil
	}).Run(t.Context())
	return exported, err
}

// value is the value of a metric's only data point.
func value(t *testing.T, metrics map[string]metricdata.Metrics, name string) int64 {
	t.Helper()
	switch data := metrics[name].Data.(type) {
	case metricdata.Gauge[int64]:
		if len(data.DataPoints) == 1 {
			return data.DataPoints[0].Value
		}
	case metricdata.Sum[int64]:
		if len(data.DataPoints) == 1 && data.IsMonotonic && !data.DataPoints[0].StartTime.IsZero() {
			return data.DataPoints[0].Value
		}
	}
	t.Fatalf("%s = %+v, want one data point", name, metrics[name])
	return 0
}

func TestRunExportsBothStores(t *testing.T) {
	t.Parallel()
	db := clickhousetest.New(t, "store_metrics_")
	if err := migrations.Up(t.Context(), migrations.Config{DSN: db.DSN, Database: db.Name}); err != nil {
		t.Fatal(err)
	}
	clickhouse, err := chClient.NewClient(db.DSN, db.Name, testConns, testTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(clickhouse.Close)

	metrics, err := run(t, genDb.New(dbtest.NewPool(t)), clickhouse)
	if err != nil {
		t.Fatal(err)
	}
	if size := value(t, metrics, "loco.postgres.database.size"); size == 0 {
		t.Error("the database takes no space")
	}
	connections := value(t, metrics, "loco.postgres.connections")
	if most := value(t, metrics, "loco.postgres.connections.max"); connections == 0 || connections > most {
		t.Errorf("connections = %d of %d, want the test's own connection within the server's maximum",
			connections, most)
	}
	disks, ok := metrics["loco.clickhouse.disk.free"].Data.(metricdata.Gauge[int64])
	if !ok || len(disks.DataPoints) == 0 || disks.DataPoints[0].Value == 0 {
		t.Errorf("free disk = %+v, want each disk's free bytes", metrics["loco.clickhouse.disk.free"])
	}
	if parts := value(t, metrics, "loco.clickhouse.parts.active"); parts == 0 {
		t.Error("the migrated database has no active parts")
	}
	value(t, metrics, "loco.clickhouse.queries.failed")
	if _, replicated := metrics["loco.clickhouse.replication.queue"]; replicated {
		t.Error("a database without replicated tables reports a replication queue")
	}
}

func TestRunExportsPostgresWhenClickHouseFails(t *testing.T) {
	t.Parallel()
	url, _ := clickhousetest.Rejecting(t, unknownTable, "UNKNOWN_TABLE")
	clickhouse, err := chClient.NewClient(url, "loco_obs", testConns, testTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(clickhouse.Close)

	metrics, err := run(t, genDb.New(dbtest.NewPool(t)), clickhouse)
	if err == nil {
		t.Error("a failed ClickHouse read returned no error")
	}
	value(t, metrics, "loco.postgres.connections")
	if _, ok := metrics["loco.clickhouse.parts.active"]; ok {
		t.Error("a failed ClickHouse read exported ClickHouse metrics")
	}
}
