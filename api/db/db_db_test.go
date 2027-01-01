package db

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/pkg/tracingtest"
	"github.com/team-loco/loco/api/reqctx"
	"github.com/team-loco/loco/internal/otelsetup"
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

func TestPoolEndsLongTransactionsAndSessionsDoNot(t *testing.T) {
	t.Parallel()
	databaseURL := os.Getenv("LOCO_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("LOCO_TEST_DATABASE_URL not set")
	}
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := NewSessionPool(t.Context(), config, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sessions.Close)
	for want, pool := range map[string]*pgxpool.Pool{
		"1min": newTestPool(t, databaseURL, noop.NewMeterProvider()),
		"0":    sessions,
	} {
		wantTransactionTimeout(t, pool, want)
	}
}

func wantTransactionTimeout(t *testing.T, pool *pgxpool.Pool, want string) {
	t.Helper()
	var got string
	if err := pool.QueryRow(t.Context(), "SHOW transaction_timeout").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("transaction_timeout = %q, want %q", got, want)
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
	sessions, sessionErr := NewSessionPool(t.Context(), sessionConfig, 0)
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
	wantTransactionTimeout(t, queryPool, "1min")
	wantTransactionTimeout(t, sessions, "0")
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

func cancellationTestPool(t *testing.T) (*pgxpool.Pool, *tracetest.SpanRecorder) {
	t.Helper()
	databaseURL := os.Getenv("LOCO_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("LOCO_TEST_DATABASE_URL not set")
	}
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(collector.Close)
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", collector.URL)
	previous, propagator := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		otel.SetTextMapPropagator(propagator)
	})
	provider, err := otelsetup.Start(t.Context(), "cancellation-test", "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if stopErr := otelsetup.Stop(provider); stopErr != nil {
			t.Error(stopErr)
		}
	})
	recorder := tracetest.NewSpanRecorder()
	provider.RegisterSpanProcessor(recorder)
	return newTestPool(t, databaseURL, noop.NewMeterProvider()), recorder
}

func TestPoolRecordsCancellationCause(t *testing.T) {
	pool, recorder := cancellationTestPool(t)
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	ctx, cancel := context.WithCancelCause(t.Context())
	ctx, parent := otel.Tracer("test").Start(ctx, "apply report")
	defer parent.End()
	cause := errors.New("agent sync stream ended: connection replaced")
	cancel(cause)
	_, err = conn.Exec(ctx, Named("CanceledReport", "SELECT 1"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("query error = %v, want context cancellation", err)
	}
	for _, span := range recorder.Ended() {
		if span.Name() != "query CanceledReport" {
			continue
		}
		if span.Status().Code != codes.Error {
			t.Fatalf("status = %v, want error", span.Status())
		}
		var message string
		for _, event := range span.Events() {
			for _, attr := range event.Attributes {
				if attr.Key == "exception.message" {
					message = attr.Value.AsString()
				}
			}
		}
		if !strings.Contains(message, cause.Error()) {
			t.Fatalf("exception.message = %q, want the sync stream reason", message)
		}
		t.Logf("pgx error: %v; span: %s; exception.message: %s", err, span.Name(), message)
		return
	}
	t.Fatal("the canceled query recorded no span")
}

func TestStreamRecheckPoolAcquireRecordsWhyMonitoringStopped(t *testing.T) {
	pool, recorder := cancellationTestPool(t)
	for range pool.Config().MaxConns {
		conn, err := pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Release)
	}
	started := make(chan struct{})
	var checks atomic.Int32
	ctx := auth.WithStreamValidation(t.Context(), auth.StreamConfig{Interval: time.Millisecond, Timeout: time.Hour},
		func(ctx context.Context) (reqctx.Principal, error) {
			switch checks.Add(1) {
			case 1:
				return reqctx.Principal{}, nil
			case 2:
				close(started)
			}
			conn, err := pool.Acquire(ctx)
			if conn != nil {
				conn.Release()
			}
			return reqctx.Principal{}, err
		})
	_, stop, err := auth.GuardStream(ctx, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if stopErr := stop(); stopErr != nil {
			t.Error(stopErr)
		}
	})
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("credential recheck did not start")
	}
	if err := stop(); err != nil {
		t.Fatalf("normal monitor stop returned an error: %v", err)
	}
	for _, span := range recorder.Ended() {
		if span.Name() != "pool.acquire" {
			continue
		}
		if !strings.Contains(span.Status().Description, "credential monitoring stopped") {
			t.Fatalf("pool.acquire status = %+v, want the monitor stop reason", span.Status())
		}
		t.Logf("pool.acquire status: %s", span.Status().Description)
		return
	}
	t.Fatal("credential recheck recorded no pool.acquire span")
}
