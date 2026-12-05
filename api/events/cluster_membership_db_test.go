package events

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
)

const (
	eventFirst           = "event first"
	assignmentFirst      = "assignment first"
	publicationFirst     = "publication first"
	refreshFirst         = "refresh first"
	publicationOperation = "publication"
	retentionOperation   = "retention"
)

func TestClusterEventMembershipSerialization(t *testing.T) {
	for _, order := range []string{eventFirst, assignmentFirst, publicationFirst, refreshFirst} {
		for _, rollback := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/rollback=%v", order, rollback), func(t *testing.T) {
				pool := dbtest.NewPool(t)
				cluster, other, deployment, build := uuid.New(), uuid.New(), uuid.New(), uuid.New()
				seedClusterAssignments(t, pool, cluster, deployment, build)
				if _, err := pool.Exec(t.Context(), `INSERT INTO clusters(id,name,region,provider,is_active,is_default)
VALUES($1,'other','test-region','kubernetes',true,false)`, other); err != nil {
					t.Fatal(err)
				}
				// Heap order differs from sequence order, so publisher/refresh overlap covers both rows.
				insert := `INSERT INTO events(seq,type,producer_type,producer_id,subject_type,subject_id)
VALUES(20,'build.created','api',$1,'build',$2),(10,'build.created','api',$1,'build',$2)`
				assign := "UPDATE builds SET cluster_id=$1 WHERE id=$2"
				publishing := order == publicationFirst || order == refreshFirst
				if publishing {
					if _, err := pool.Exec(t.Context(), insert, cluster, build); err != nil {
						t.Fatal(err)
					}
				}
				tx, err := pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer rollbackClusterTransaction(t, tx)
				switch order {
				case eventFirst:
					_, err = tx.Exec(t.Context(), insert, cluster, build)
				case assignmentFirst, refreshFirst:
					_, err = tx.Exec(t.Context(), assign, other, build)
				case publicationFirst:
					q := genDb.New(tx)
					var position int64
					position, err = q.LockEventStreamCounter(t.Context())
					if err == nil {
						_, err = q.PublishEvents(
							t.Context(),
							genDb.PublishEventsParams{Position: position, BatchSize: 500},
						)
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				done := make(chan error, 1)
				go func() {
					switch order {
					case eventFirst, publicationFirst:
						_, assignErr := pool.Exec(ctx, assign, other, build)
						done <- assignErr
					case assignmentFirst:
						_, insertErr := pool.Exec(ctx, insert, cluster, build)
						done <- insertErr
					case refreshFirst:
						done <- Publish(ctx, pool)
					}
				}()
				// Wait for the actual conflict rather than relying on goroutine timing.
				dbtest.WaitForLockWaiters(t, pool, 1)
				if rollback {
					err = tx.Rollback(t.Context())
				} else {
					err = tx.Commit(t.Context())
				}
				if err != nil {
					t.Error(err)
				}
				if err = <-done; err != nil {
					t.Fatal(err)
				}
				want := []int64{10, 20}
				if order == eventFirst && rollback {
					want = nil
				}
				assignedOther := !rollback || (order != assignmentFirst && order != refreshFirst)
				assertClusterMembership(t, pool, cluster, want)
				otherWant := want
				if !assignedOther {
					otherWant = nil
				}
				assertClusterMembership(t, pool, other, otherWant)
				published := publishing && (order != publicationFirst || !rollback)
				assertClusterPublicationPositions(t, pool, published)
				// Pruning an assignment removes only that reason; direct producer membership survives.
				if _, err = pool.Exec(
					t.Context(),
					"UPDATE deployment_requests SET build_id=NULL WHERE id=$1",
					deployment,
				); err != nil {
					t.Fatal(err)
				}
				if _, err = pool.Exec(t.Context(), "DELETE FROM builds WHERE id=$1", build); err != nil {
					t.Fatal(err)
				}
				assertClusterMembership(t, pool, cluster, want)
				assertClusterMembership(t, pool, other, nil)
			})
		}
	}
}

func TestClusterEventConcurrentRegionalAssignments(t *testing.T) {
	pool := dbtest.NewPool(t)
	cluster, other, deployment, build := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	seedClusterAssignments(t, pool, cluster, deployment, build)
	if _, err := pool.Exec(
		t.Context(),
		`INSERT INTO clusters(id,name,region,provider,is_active,is_default) VALUES($1,'other',
    'test-region','kubernetes',true,false);`,
		other,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO events(type,producer_type,deployment_id)
VALUES('deployment.created','api',$1)`, deployment); err != nil {
		t.Fatal(err)
	}
	var seq int64
	if err := pool.QueryRow(t.Context(), "SELECT seq FROM events").Scan(&seq); err != nil {
		t.Fatal(err)
	}
	txs := make([]pgx.Tx, 2)
	for i := range txs {
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		txs[i] = tx
		t.Cleanup(func() {
			if rollbackErr := tx.Rollback(t.Context()); rollbackErr != nil && !errors.Is(rollbackErr, pgx.ErrTxClosed) {
				t.Error(rollbackErr)
			}
		})
		// Both FK checks may already hold KEY SHARE before either statement trigger runs.
		if _, err = tx.Exec(
			t.Context(),
			"SELECT id FROM deployment_requests WHERE id=$1 FOR KEY SHARE",
			deployment,
		); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 2)
	for i, tx := range txs {
		go func() {
			_, err := tx.Exec(ctx, `INSERT INTO deployment_region_results(deployment_id,cluster_id,region,outcome)
VALUES($1,$2,$3,'running')`, deployment, other, fmt.Sprintf("race-region-%d", i))
			if err == nil {
				err = tx.Commit(ctx)
			} else {
				err = errors.Join(err, tx.Rollback(ctx))
			}
			done <- err
		}()
	}
	for range txs {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if t.Failed() {
		return
	}
	assertClusterMembership(t, pool, cluster, []int64{seq})
	assertClusterMembership(t, pool, other, []int64{seq})
	var regions int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM deployment_regions WHERE deployment_id=$1", deployment).
		Scan(&regions); err != nil {
		t.Fatal(err)
	}
	if regions != 3 {
		t.Fatalf("resolved regions=%d want=3", regions)
	}
}

func assertClusterMembership(t *testing.T, pool *pgxpool.Pool, cluster uuid.UUID, want []int64) {
	t.Helper()
	rows, err := pool.Query(t.Context(), "SELECT seq FROM event_clusters WHERE cluster_id=$1 ORDER BY seq", cluster)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("cluster=%s keys=%v want=%v", cluster, got, want)
	}
	var mismatches int
	if err = pool.QueryRow(t.Context(), `SELECT count(*) FROM event_clusters k JOIN events e USING(seq)
WHERE k.cluster_id=$1 AND (k.stream_position IS DISTINCT FROM e.stream_position
    OR k.event_type IS DISTINCT FROM e.type)`,
		cluster,
	).Scan(&mismatches); err != nil {
		t.Fatal(err)
	}
	if mismatches != 0 {
		t.Fatalf("%d membership positions/types differ from events", mismatches)
	}
	entries, err := List(t.Context(), pool, Query{ClusterID: &cluster, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	seqs := make([]int64, len(entries))
	for i, e := range entries {
		seqs[len(entries)-1-i] = e.Seq
	}
	if !slices.Equal(seqs, want) {
		t.Fatalf("history=%v want=%v", seqs, want)
	}

	stream, err := List(t.Context(), pool, Query{ClusterID: &cluster, Stream: true, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	expected := make([]Entry, 0, len(entries))
	for _, e := range entries {
		if e.StreamPosition != nil {
			expected = append(expected, e)
		}
	}
	slices.SortFunc(expected, func(a, b Entry) int { return int(*a.StreamPosition - *b.StreamPosition) })
	if len(stream) != len(expected) {
		t.Fatalf("stream rows=%d want=%d", len(stream), len(expected))
	}
	for i, e := range stream {
		if e.Seq != expected[i].Seq || *e.StreamPosition != *expected[i].StreamPosition {
			t.Fatalf("stream row=%v want=%v", e, expected[i])
		}
	}
	if len(stream) > 0 {
		tail, err := List(
			t.Context(),
			pool,
			Query{ClusterID: &cluster, Stream: true, AfterPosition: stream[len(stream)-1].StreamPosition, Limit: 100},
		)
		if err != nil || len(tail) != 0 {
			t.Fatalf("replayed stream=%v: %v", tail, err)
		}
	}
}

func TestClusterEventPublicationAndRetentionLockOrder(t *testing.T) {
	for _, operation := range []string{publicationOperation, retentionOperation} {
		t.Run(operation, func(t *testing.T) {
			pool := dbtest.NewPool(t)
			cluster := uuid.New()
			// The UPDATE/DELETE target's heap order must not establish the lock order.
			if _, err := pool.Exec(t.Context(), `INSERT INTO events(seq,type,producer_type,producer_id,recorded_at)
VALUES(20,'build.created','api',$1,'2026-01-01'),(10,'build.created','api',$1,'2026-01-01')`, cluster); err != nil {
				t.Fatal(err)
			}
			if operation == retentionOperation {
				if err := Publish(t.Context(), pool); err != nil {
					t.Fatal(err)
				}
			}
			blocker, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer rollbackClusterTransaction(t, blocker)
			if _, err = blocker.Exec(t.Context(), "SELECT seq FROM events WHERE seq=10 FOR NO KEY UPDATE"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				if operation == publicationOperation {
					done <- Publish(ctx, pool)
					return
				}
				_, deleteErr := genDb.New(pool).
					DeleteEventsBefore(ctx, genDb.DeleteEventsBeforeParams{
						Cutoff:    time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
						BatchSize: 500,
					})
				done <- deleteErr
			}()
			dbtest.WaitForLockWaiters(t, pool, 1)
			probe, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer rollbackClusterTransaction(t, probe)
			if _, err = probe.Exec(
				t.Context(),
				"SELECT seq FROM events WHERE seq=20 FOR NO KEY UPDATE NOWAIT",
			); err != nil {
				t.Errorf("%s locked the later event before the blocked earlier event: %v", operation, err)
			}
			if err = probe.Rollback(t.Context()); err != nil {
				t.Error(err)
			}
			if err = blocker.Rollback(t.Context()); err != nil {
				t.Error(err)
			}
			if err = <-done; err != nil {
				t.Fatal(err)
			}
			want := []int64{10, 20}
			if operation == retentionOperation {
				want = nil
			}
			assertClusterMembership(t, pool, cluster, want)
			if operation == publicationOperation {
				var correct int
				if err = pool.QueryRow(t.Context(), `SELECT count(*) FROM events WHERE (seq,stream_position) IN ((10,1),(20,2))`).
					Scan(&correct); err != nil {
					t.Fatal(err)
				}
				if correct != 2 {
					t.Fatalf("correct publication positions=%d want=2", correct)
				}
			}
		})
	}
}

func assertClusterPublicationPositions(t *testing.T, pool *pgxpool.Pool, published bool) {
	t.Helper()

	var positions []int64
	rows, err := pool.Query(
		t.Context(),
		"SELECT stream_position FROM events WHERE stream_position IS NOT NULL ORDER BY seq",
	)
	if err != nil {
		t.Fatal(err)
	}
	positions, err = pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	expected := []int64(nil)
	if published {
		expected = []int64{2, 3}
	} // The fixture's request audit record publishes first.
	if !slices.Equal(positions, expected) {
		t.Fatalf("positions=%v want=%v", positions, expected)
	}
}

func rollbackClusterTransaction(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if rollbackErr := tx.Rollback(
		context.Background(),
	); rollbackErr != nil &&
		!errors.Is(rollbackErr, pgx.ErrTxClosed) {
		t.Error(rollbackErr)
	}
}
