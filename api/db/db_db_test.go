package db

import (
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace"

	"github.com/team-loco/loco/api/pkg/tracingtest"
)

func newTestPool(t *testing.T, databaseURL string, meters metric.MeterProvider) *pgxpool.Pool {
	t.Helper()
	config := Config{URL: databaseURL, MaxConns: 2, StatementTimeout: 1500 * time.Millisecond}
	pool, err := NewPool(t.Context(), config, meters)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestPoolSetsTheStatementTimeout(t *testing.T) {
	t.Parallel()
	databaseURL := os.Getenv("LOCO_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("LOCO_TEST_DATABASE_URL not set")
	}
	var timeout string
	if err := newTestPool(
		t,
		databaseURL,
		noop.NewMeterProvider(),
	).QueryRow(t.Context(), "SHOW statement_timeout").
		Scan(&timeout); err != nil {
		t.Fatal(err)
	}
	if timeout != "1500ms" {
		t.Fatalf("statement_timeout = %q, want 1500ms", timeout)
	}
}

func TestPoolRecordsQuerySpansUnderTheCaller(t *testing.T) {
	databaseURL := os.Getenv("LOCO_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("LOCO_TEST_DATABASE_URL not set")
	}
	recorder := tracingtest.Record(t)
	pool := newTestPool(t, databaseURL, noop.NewMeterProvider())
	ctx := tracingtest.StartParent(t)
	if _, execErr := pool.Exec(ctx, "SELECT 1"); execErr != nil {
		t.Fatal(execErr)
	}
	parentID := trace.SpanContextFromContext(ctx).SpanID()
	for _, span := range recorder.Ended() {
		if span.Parent().SpanID() == parentID {
			return
		}
	}
	t.Fatal("the query recorded no span under the caller's span")
}

func TestPoolNamesHandBuiltQuerySpans(t *testing.T) {
	databaseURL := os.Getenv("LOCO_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("LOCO_TEST_DATABASE_URL not set")
	}
	recorder := tracingtest.Record(t)
	pool := newTestPool(t, databaseURL, noop.NewMeterProvider())
	ctx := tracingtest.StartParent(t)
	if _, execErr := pool.Exec(ctx, Named("ListProbes", "WITH p AS (SELECT 1) SELECT * FROM p")); execErr != nil {
		t.Fatal(execErr)
	}
	var names []string
	for _, span := range recorder.Ended() {
		if span.Name() == "query ListProbes" {
			return
		}
		names = append(names, span.Name())
	}
	t.Fatalf("spans %q include no query ListProbes", names)
}

func TestPoolRecordsItsUsage(t *testing.T) {
	t.Parallel()
	databaseURL := os.Getenv("LOCO_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("LOCO_TEST_DATABASE_URL not set")
	}
	reader := sdkmetric.NewManualReader()
	pool := newTestPool(t, databaseURL, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()

	var collected metricdata.ResourceMetrics
	if err = reader.Collect(t.Context(), &collected); err != nil {
		t.Fatal(err)
	}
	values := map[string]int64{}
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Gauge[int64]:
				values[m.Name] = data.DataPoints[0].Value
			case metricdata.Sum[int64]:
				values[m.Name] = data.DataPoints[0].Value
			}
		}
	}
	if values["pgxpool.max_connections"] != 2 || values["pgxpool.acquired_connections"] != 1 {
		t.Fatalf("pool metrics = %v, want 2 max and 1 acquired connections", values)
	}
}
