package audit_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/audit"
	apiDb "github.com/team-loco/loco/api/db"
	"github.com/team-loco/loco/internal/logquery"
)

const (
	shortStatementTimeout = 100 * time.Millisecond
	queryCanceled         = "57014"
	waitPollInterval      = 10 * time.Millisecond
)

func TestSearchOutlastsThePoolStatementTimeout(t *testing.T) {
	f := newFixture(t)
	short := f.shortTimeoutPool(t)
	text := audit.Query{OrgID: f.orgID, Filter: logquery.Text{Value: "ada"}, Limit: 10}
	field := audit.Query{OrgID: f.orgID, Filter: logquery.Field{Key: "actor", Value: "ada"}, Limit: 10}
	reads := map[string]func() error{
		"list text": func() error {
			_, err := audit.List(t.Context(), short, text)
			return err
		},
		"count text": func() error {
			_, err := audit.Count(t.Context(), short, text)
			return err
		},
		"list field": func() error {
			_, err := audit.List(t.Context(), short, field)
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

func TestReadWithoutFilterKeepsThePoolStatementTimeout(t *testing.T) {
	f := newFixture(t)
	short := f.shortTimeoutPool(t)
	defer f.lockRecords(t)()
	_, err := audit.List(t.Context(), short, audit.Query{OrgID: f.orgID, Limit: 10})
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != queryCanceled {
		t.Fatalf("read blocked past the pool statement timeout = %v, want a statement timeout", err)
	}
}

// shortTimeoutPool opens a pool on the fixture's database whose statement timeout is shortStatementTimeout.
func (f fixture) shortTimeoutPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := apiDb.NewPool(t.Context(), apiDb.Config{
		URL: f.pool.Config().ConnString(), MaxConns: 2, StatementTimeout: shortStatementTimeout,
	})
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
