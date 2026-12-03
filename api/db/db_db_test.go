package db

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace"

	"github.com/team-loco/loco/api/db/dbtest"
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

// The API Tests job supplies a real PgBouncer with a single backend. Holding
// client connections while querying proves multiplexing rather than pgx reuse.
func TestTransactionPool(t *testing.T) {
	address := os.Getenv("LOCO_TEST_POOL_ADDRESS")
	if address == "" {
		t.Skip("LOCO_TEST_POOL_ADDRESS not set")
	}
	direct := dbtest.NewPool(t)
	// Production's database owner is not a PostgreSQL superuser.
	role := "pool_" + direct.Config().ConnConfig.Database
	roleSQL := pgx.Identifier{role}.Sanitize()
	if _, err := direct.Exec(t.Context(), "CREATE ROLE "+roleSQL+" LOGIN PASSWORD 'synthetic'"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := direct.Exec(context.Background(), "DROP ROLE "+roleSQL); err != nil {
			t.Error(err)
		}
	})
	parsed, parseErr := url.Parse(direct.Config().ConnConfig.ConnString())
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	parsed.User = url.UserPassword(role, "synthetic")
	databaseURL := parsed.String()
	queryPool, poolErr := NewPool(t.Context(), Config{
		URL: databaseURL, PoolAddress: address,
		MaxConns: 25, MinConns: 20, StatementTimeout: 50 * time.Millisecond,
	}, noop.NewMeterProvider())
	if poolErr != nil {
		t.Fatal(poolErr)
	}
	t.Cleanup(queryPool.Close)
	sessionConfig, parseSessionErr := pgx.ParseConfig(databaseURL)
	if parseSessionErr != nil {
		t.Fatal(parseSessionErr)
	}
	sessions, sessionErr := NewSessionPool(t.Context(), sessionConfig)
	if sessionErr != nil {
		t.Fatal(sessionErr)
	}
	t.Cleanup(sessions.Close)
	connections := make([]*pgxpool.Conn, 0, 25)
	pids := map[int]bool{}
	for range 25 {
		conn, acquireErr := queryPool.Acquire(t.Context())
		if acquireErr != nil {
			t.Fatal(acquireErr)
		}
		t.Cleanup(conn.Release)
		connections = append(connections, conn)
		var pid int
		if err := conn.QueryRow(t.Context(), "SELECT pg_backend_pid()").Scan(&pid); err != nil {
			t.Fatal(err)
		}
		pids[pid] = true
	}
	if len(pids) > 5 {
		t.Fatalf("25 held clients used %d PostgreSQL backends, want at most 5", len(pids))
	}
	for i, conn := range connections {
		tx, beginErr := conn.Begin(t.Context())
		if beginErr != nil {
			t.Fatal(beginErr)
		}
		var got int
		if err := tx.QueryRow(t.Context(), "SELECT $1::integer", i).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != i {
			t.Fatalf("prepared query returned %d, want %d", got, i)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, conn := range connections {
		conn.Release()
	}
	for range 3 {
		_, timeoutErr := queryPool.Exec(t.Context(), "SELECT pg_sleep(0.15)")
		var pgErr *pgconn.PgError
		if !errors.As(timeoutErr, &pgErr) || pgErr.Code != "57014" {
			t.Fatalf("short client's timeout = %v, want SQLSTATE 57014", timeoutErr)
		}
		if _, err := sessions.Exec(t.Context(), "SELECT pg_sleep(0.15)"); err != nil {
			t.Fatalf("direct session inherited the pooled timeout: %v", err)
		}
	}
	changed, err := NewPool(t.Context(), Config{
		URL: databaseURL, PoolAddress: address, MaxConns: 1, StatementTimeout: 2 * time.Second,
	}, noop.NewMeterProvider())
	if changed != nil {
		t.Cleanup(changed.Close)
	}
	if err == nil || !strings.Contains(err.Error(), "recycle PgBouncer") {
		t.Fatalf("changed timeout against existing backends = %v, want recycle error", err)
	}
	t.Logf(
		"25 held clients used %d PostgreSQL backends; prepared transactions and query timeouts passed",
		len(pids),
	)
}
