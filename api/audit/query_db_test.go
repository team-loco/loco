package audit_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric/noop"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/audit"
	apiDb "github.com/team-loco/loco/api/db"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/internal/logquery"
)

const (
	searchTimeout         = time.Minute
	searchTerm            = "ada"
	shortStatementTimeout = 100 * time.Millisecond
	queryCanceled         = "57014"
	waitPollInterval      = 10 * time.Millisecond
	// unfilteredReadBound ends a read that outlives the pool statement timeout by far.
	unfilteredReadBound = 5 * time.Second
)

func TestSearchOutlastsThePoolStatementTimeout(t *testing.T) {
	f := newFixture(t)
	short := f.shortTimeoutPool(t)
	text := audit.Query{OrgID: f.orgID, Filter: logquery.Text{Value: searchTerm}, Limit: 10}
	field := audit.Query{OrgID: f.orgID, Filter: logquery.Field{Key: "actor", Value: searchTerm}, Limit: 10}
	reads := map[string]func() error{
		"list text": func() error {
			_, err := audit.List(t.Context(), short, searchTimeout, text)
			return err
		},
		"count text": func() error {
			_, err := audit.Count(t.Context(), short, searchTimeout, text)
			return err
		},
		"list field": func() error {
			_, err := audit.List(t.Context(), short, searchTimeout, field)
			return err
		},
	}
	for name, read := range reads {
		t.Run(name, func(t *testing.T) {
			release := f.lockRecords(t)
			done := make(chan error, 1)
			go func() { done <- read() }()
			f.waitForLockWaitLongerThan(t, shortStatementTimeout, done)
			release()
			if err := <-done; err != nil {
				t.Fatalf("search blocked past the pool statement timeout failed: %v", err)
			}
		})
	}
}

func TestReadWithoutFilterKeepsThePoolStatementTimeoutAfterSearches(t *testing.T) {
	f := newFixture(t)
	short := f.shortTimeoutPool(t)
	search := audit.Query{OrgID: f.orgID, Filter: logquery.Text{Value: searchTerm}, Limit: 10}
	connection := backendPID(t, short)
	if _, err := audit.List(t.Context(), short, searchTimeout, search); err != nil {
		t.Fatal(err)
	}
	release := f.lockRecords(t)
	done := make(chan error, 1)
	go func() {
		_, err := audit.List(t.Context(), short, searchTimeout, search)
		done <- err
	}()
	dbtest.WaitForLockWaiters(t, f.pool, 1)
	if _, err := f.pool.Exec(t.Context(), "SELECT pg_cancel_backend($1)", connection); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !canceled(err) {
		t.Fatalf("canceled search = %v, want a canceled statement", err)
	}
	if got := backendPID(t, short); got != connection {
		t.Fatalf("pool connection %d replaced by %d", connection, got)
	}
	ctx, cancel := context.WithTimeout(t.Context(), unfilteredReadBound)
	defer cancel()
	_, err := audit.List(ctx, short, searchTimeout, audit.Query{OrgID: f.orgID, Limit: 10})
	if !canceled(err) {
		t.Fatalf("read blocked past the pool statement timeout = %v, want a statement timeout", err)
	}
	release()
}

func canceled(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == queryCanceled
}

func backendPID(t *testing.T, pool *pgxpool.Pool) int32 {
	t.Helper()
	var pid int32
	if err := pool.QueryRow(t.Context(), "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return pid
}

// shortTimeoutPool opens a one-connection pool on the fixture's database with shortStatementTimeout.
func (f fixture) shortTimeoutPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := apiDb.NewPool(t.Context(), apiDb.Config{
		URL: f.pool.Config().ConnString(), MaxConns: 1, StatementTimeout: shortStatementTimeout,
	}, noop.NewMeterProvider())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// lockRecords blocks every read of the audit records until the returned release is called.
func (f fixture) lockRecords(t *testing.T) func() {
	t.Helper()
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(t.Context(), "LOCK TABLE audit_log IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	release := func() {
		if err := tx.Rollback(context.Background()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Error(err)
		}
	}
	t.Cleanup(release)
	return release
}

// waitForLockWaitLongerThan blocks until a session has waited on a lock for longer than d, failing if done first.
func (f fixture) waitForLockWaitLongerThan(t *testing.T, d time.Duration, done <-chan error) {
	t.Helper()
	ticker := time.NewTicker(waitPollInterval)
	defer ticker.Stop()
	for {
		var waiting bool
		if err := f.pool.QueryRow(t.Context(),
			`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database()
			AND wait_event_type = 'Lock' AND clock_timestamp() - query_start > $1)`, d,
		).Scan(&waiting); err != nil {
			t.Fatalf("find lock waiters: %v", err)
		}
		if waiting {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("read ended while the audit records were locked: %v", err)
		case <-t.Context().Done():
			t.Fatal("no session waited on the audit records lock")
		case <-ticker.C:
		}
	}
}
