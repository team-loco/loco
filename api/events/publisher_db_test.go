package events_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
)

func TestPublisherIgnoresOtherDatabasesAndRollbacks(t *testing.T) {
	pool, other := dbtest.NewPool(t), dbtest.NewPool(t)
	tx, err := other.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rollbackOnCleanup(t, tx)
	if _, err = tx.Exec(t.Context(), "SELECT pg_current_xact_id()"); err != nil {
		t.Fatal(err)
	}
	org := uuid.New()
	if err = events.Observe(
		t.Context(),
		genDb.New(pool),
		events.Observation{Type: events.BuildCreated, OrgID: &org},
	); err != nil {
		t.Fatal(err)
	}
	rollback, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rollbackOnCleanup(t, rollback)
	if err = events.Observe(
		t.Context(),
		genDb.New(rollback),
		events.Observation{Type: events.BuildCanceled},
	); err != nil {
		t.Fatal(err)
	}
	if err = rollback.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = events.Publish(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	rows, err := events.List(t.Context(), pool, events.Query{Stream: true, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if got := eventTypesOf(rows); !slices.Equal(got, []string{events.BuildCreated}) {
		t.Fatalf("stream = %v, want %s", got, events.BuildCreated)
	}
	scoped, err := events.List(t.Context(), pool, events.Query{OrgID: org, Stream: true, Limit: 10})
	if err != nil || len(scoped) != 1 {
		t.Fatalf("org stream = %v (%v)", scoped, err)
	}
}

func TestConcurrentPublishersAssignGapFreePositions(t *testing.T) {
	pool := dbtest.NewPool(t)
	if _, err := pool.Exec(
		t.Context(),
		"INSERT INTO events(type, producer_type) SELECT 'build.created', 'api' FROM generate_series(1, 1000)",
	); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 2 {
		wg.Go(func() {
			<-start
			if err := events.Publish(t.Context(), pool); err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	rows, err := events.List(t.Context(), pool, events.Query{Stream: true, Limit: 1001})
	if err != nil || len(rows) != 1000 {
		t.Fatalf("published %d (%v)", len(rows), err)
	}
	for i, row := range rows {
		if row.StreamPosition == nil || *row.StreamPosition != int64(i+1) {
			t.Fatalf("position %d = %v", i, row.StreamPosition)
		}
	}
	if err = events.Publish(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	rows, err = events.List(
		t.Context(),
		pool,
		events.Query{Stream: true, AfterPosition: new(int64(1000)), Limit: 1},
	)
	if err != nil || len(rows) != 0 {
		t.Fatalf("duplicate publication: %v (%v)", rows, err)
	}
}

func TestPublishDrainsABacklogLargerThanABatch(t *testing.T) {
	pool := dbtest.NewPool(t)
	const backlog = 2*events.PublishBatchSize + 1
	if _, err := pool.Exec(
		t.Context(),
		"INSERT INTO events(type, producer_type) SELECT 'build.created', 'api' FROM generate_series(1, $1::int)",
		backlog,
	); err != nil {
		t.Fatal(err)
	}
	if err := events.Publish(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	rows, err := events.List(t.Context(), pool, events.Query{Stream: true, Limit: backlog + 1})
	if err != nil || len(rows) != backlog {
		t.Fatalf("published %d of %d (%v)", len(rows), backlog, err)
	}
}

func TestPublisherStreamsLateCommitOnce(t *testing.T) {
	pool := dbtest.NewPool(t)
	org := uuid.New()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rollbackOnCleanup(t, tx)
	first := events.Observation{Type: events.BuildCreated, OrgID: &org}
	if err = events.Observe(t.Context(), genDb.New(tx), first); err != nil {
		t.Fatal(err)
	}
	second := first
	second.Type = events.BuildStarted
	if err = events.Observe(t.Context(), genDb.New(pool), second); err != nil {
		t.Fatal(err)
	}
	if err = events.Publish(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	query := events.Query{OrgID: org, Stream: true, Limit: 10}
	rows, err := events.List(t.Context(), pool, query)
	if err != nil || len(rows) != 1 || rows[0].Type != second.Type {
		t.Fatalf("first batch = %v (%v)", rows, err)
	}
	query.AfterPosition = rows[0].StreamPosition
	if err = tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = events.Publish(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	rows, err = events.List(t.Context(), pool, query)
	if err != nil || len(rows) != 1 || rows[0].Type != first.Type {
		t.Fatalf("late batch = %v (%v)", rows, err)
	}
	query.AfterPosition = rows[0].StreamPosition
	rows, err = events.List(t.Context(), pool, query)
	if err != nil || len(rows) != 0 {
		t.Fatalf("duplicates = %v (%v)", rows, err)
	}
}

func rollbackOnCleanup(t *testing.T, tx pgx.Tx) {
	t.Helper()
	t.Cleanup(func() {
		if err := tx.Rollback(context.Background()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("rollback: %v", err)
		}
	})
}

func eventTypesOf(rows []events.Entry) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Type
	}
	return out
}
