package webhooks_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/webhooks"
)

const deliveryTimeout = 30 * time.Second

var errRollback = errors.New("roll back")

func TestARunningClientSendsQueuedDeliveries(t *testing.T) {
	f := newFixture(t)
	hook, secret := f.webhook(t, f.workspaceID)
	r := newReceiver(t, secret)
	f.setURL(t, hook.ID, r.srv.URL)
	workers := river.NewWorkers()
	river.AddWorker(workers, f.worker(f.provider, true))
	client, err := river.NewClient(riverpgxv5.New(f.pool), &river.Config{
		Queues:  map[string]river.QueueConfig{webhooks.Queue: {MaxWorkers: 1}},
		Workers: workers,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = client.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if stopErr := client.Stop(context.Background()); stopErr != nil {
			t.Error(stopErr)
		}
	})

	f.record(t, f.workspaceID, events.BuildFailed)
	deadline := time.Now().Add(deliveryTimeout)
	for f.deliveries(t, hook.ID)[0].Status != webhooks.StatusSucceeded {
		if time.Now().After(deadline) {
			t.Fatalf("delivery = %+v, want succeeded", f.deliveries(t, hook.ID)[0])
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got := r.types(); len(got) != 1 || got[0] != events.BuildFailed {
		t.Fatalf("receiver got %v, want one %s", got, events.BuildFailed)
	}
}

func TestARolledBackRecordQueuesNoDelivery(t *testing.T) {
	f := newFixture(t)
	f.webhook(t, f.workspaceID)
	workspaceID := f.workspaceID
	err := pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
		if observeErr := events.Observe(t.Context(), genDb.New(tx), events.Observation{
			Type: events.BuildFailed, WorkspaceID: &workspaceID,
		}); observeErr != nil {
			return observeErr
		}
		var queued int
		if countErr := tx.QueryRow(t.Context(), "SELECT count(*) FROM river_job").Scan(&queued); countErr != nil {
			return countErr
		}
		if queued != 1 {
			t.Errorf("jobs inside the transaction = %d, want 1", queued)
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatal(err)
	}
	var deliveries, jobs int
	if err = f.pool.QueryRow(t.Context(),
		"SELECT (SELECT count(*) FROM webhook_deliveries), (SELECT count(*) FROM river_job)",
	).Scan(&deliveries, &jobs); err != nil {
		t.Fatal(err)
	}
	if deliveries != 0 || jobs != 0 {
		t.Fatalf("after rollback: %d deliveries, %d jobs, want none", deliveries, jobs)
	}
}

func TestAJobRunAgainAfterItsOutcomeSendsNothing(t *testing.T) {
	f := newFixture(t)
	hook, secret := f.webhook(t, f.workspaceID)
	r := newReceiver(t, secret)
	f.setURL(t, hook.ID, r.srv.URL)
	f.record(t, f.workspaceID, events.BuildFailed)
	worker := f.worker(f.provider, true)
	f.deliverDue(t.Context(), t, worker)
	if _, err := f.pool.Exec(t.Context(), "UPDATE river_job SET state = 'available', finalized_at = NULL"); err != nil {
		t.Fatal(err)
	}
	f.deliverDue(t.Context(), t, worker)
	if got := len(r.types()); got != 1 {
		t.Fatalf("receiver got %d deliveries, want 1", got)
	}
	if row := f.deliveries(t, hook.ID)[0]; row.Status != webhooks.StatusSucceeded || row.Attempts != 1 {
		t.Fatalf("delivery = %+v, want succeeded after one attempt", row)
	}
}

func TestAJobWhoseDeliveryIsGoneCompletes(t *testing.T) {
	f := newFixture(t)
	hook, _ := f.webhook(t, f.workspaceID)
	f.record(t, f.workspaceID, events.BuildFailed)
	var jobID int64
	if err := f.pool.QueryRow(t.Context(), "SELECT id FROM river_job").Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), "DELETE FROM webhooks WHERE id = $1", hook.ID); err != nil {
		t.Fatal(err)
	}
	f.deliverDue(t.Context(), t, f.worker(f.provider, true))
	var state string
	err := f.pool.QueryRow(t.Context(), "SELECT state FROM river_job WHERE id = $1", jobID).Scan(&state)
	if err != nil {
		t.Fatal(err)
	}
	if state != "completed" {
		t.Fatalf("job of a deleted delivery = %s, want completed", state)
	}
}
