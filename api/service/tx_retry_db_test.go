package service

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/team-loco/loco/api/db/dbtest"
)

func TestWithTxRunsATransactionAgainAfterADeadlock(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	ctx := t.Context()
	firstHeld, otherHeld := make(chan struct{}), make(chan struct{})
	otherDone := make(chan error, 1)
	go func() {
		<-firstHeld
		tx, err := pool.Begin(context.Background())
		if err != nil {
			otherDone <- err
			return
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		// Only the transaction under test detects the deadlock.
		if _, err = tx.Exec(ctx, "SET LOCAL deadlock_timeout = '1h'"); err != nil {
			otherDone <- err
			return
		}
		if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(2)"); err != nil {
			otherDone <- err
			return
		}
		close(otherHeld)
		if _, err = tx.Exec(context.Background(), "SELECT pg_advisory_xact_lock(1)"); err != nil {
			otherDone <- err
			return
		}
		otherDone <- tx.Commit(context.Background())
	}()

	attempts := 0
	err := inTx(ctx, pool, func(tx pgx.Tx) error {
		attempts++
		if _, lockErr := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(1)"); lockErr != nil {
			return lockErr
		}
		if attempts == 1 {
			close(firstHeld)
			<-otherHeld
			dbtest.WaitForLockWaiters(t, pool, 1)
		}
		_, lockErr := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(2)")
		return lockErr
	})
	if otherErr := <-otherDone; otherErr != nil {
		t.Fatalf("the other transaction: %v", otherErr)
	}
	if err != nil {
		t.Fatalf("inTx = %v after %d attempts", err, attempts)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
}
