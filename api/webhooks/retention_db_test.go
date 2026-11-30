package webhooks_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/webhooks"

	"github.com/riverqueue/river/rivertype"
)

func insertInstallHook(t *testing.T, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := pool.QueryRow(t.Context(), `
		INSERT INTO webhooks (kind, url, provider, kek_id, wrapped_dek, secret)
		VALUES ('install', 'https://hooks.example.test', 'transit', 'v1', '\x00', '\x00') RETURNING id`).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func deliveryCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM webhook_deliveries`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDeliveryRetentionDeletesOldRowsAndKeepsRecentOnes(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	hookID := insertInstallHook(t, pool)
	if _, err := pool.Exec(t.Context(), `
		INSERT INTO webhook_deliveries (webhook_id, event_seq, record_type, record_id, created_at)
		SELECT $1, nextval('record_seq'), 'org.created', uuidv7(), now() - $2::interval FROM generate_series(1, $3)`,
		hookID, "31 days", webhooks.RetentionBatch+1); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `
		INSERT INTO webhook_deliveries (webhook_id, event_seq, record_type, record_id, created_at)
		VALUES ($1, nextval('record_seq'), 'org.created', uuidv7(), now() - interval '29 days')`, hookID); err != nil {
		t.Fatal(err)
	}
	if err := webhooks.DeleteExpired(t.Context(), genDb.New(pool), webhooks.DeliveryRetention); err != nil {
		t.Fatal(err)
	}
	if n := deliveryCount(t, pool); n != 1 {
		t.Fatalf("deliveries left = %d, want the recent one", n)
	}
}

func TestDeliveriesSurviveEventAndAuditDeletion(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	insertInstallHook(t, pool)
	if err := pool.QueryRow(t.Context(), `
		INSERT INTO events (type, producer_type, occurred_at, recorded_at)
		VALUES ('build.failed', 'api', now() - interval '2 hours', now() - interval '2 hours')
		RETURNING seq`).Scan(new(int64)); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), `
		INSERT INTO audit_log (action, principal_type, credential_type, occurred_at)
		VALUES ('org.updated', 'system', 'none', now() - interval '2 hours') RETURNING seq`).Scan(new(int64)); err != nil {
		t.Fatal(err)
	}
	if n := deliveryCount(t, pool); n != 2 {
		t.Fatalf("deliveries before deletion = %d, want one per record", n)
	}
	if err := events.Publish(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	q := genDb.New(pool)
	if _, err := q.ExpireAuditRecords(t.Context(), genDb.ExpireAuditRecordsParams{
		Cutoff: time.Now().Add(-time.Hour), BatchSize: 10,
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := q.DeleteEventsBefore(t.Context(), genDb.DeleteEventsBeforeParams{
		Cutoff: time.Now().Add(-time.Hour), BatchSize: 10,
	}); err != nil || n != 1 {
		t.Fatalf("deleted %d events (%v), want 1", n, err)
	}
	var records, evts int
	err := pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM audit_log), (SELECT count(*) FROM events)`).
		Scan(&records, &evts)
	if err != nil {
		t.Fatal(err)
	}
	if records != 0 {
		t.Fatalf("audit records left = %d, want none", records)
	}
	if evts != 0 {
		t.Fatalf("events left = %d, want none", evts)
	}
	if n := deliveryCount(t, pool); n != 2 {
		t.Fatalf("deliveries left = %d, want both", n)
	}
}

func TestHistoryListsDeliveriesAfterTheirRecordIsDeleted(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	hook, _ := f.webhook(t, f.workspaceID)
	f.record(t, f.workspaceID, events.BuildFailed)
	if _, err := f.pool.Exec(t.Context(), `DELETE FROM events`); err != nil {
		t.Fatal(err)
	}
	rows := f.deliveries(t, hook.ID)
	if len(rows) != 1 {
		t.Fatalf("deliveries = %d, want 1", len(rows))
	}
	if rows[0].EventType != events.BuildFailed {
		t.Fatalf("event type = %q, want %q", rows[0].EventType, events.BuildFailed)
	}
}

func TestDeliveryWhoseRecordIsDeletedFailsOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	hook, _ := f.webhook(t, f.workspaceID)
	f.record(t, f.workspaceID, events.BuildFailed)
	if _, err := f.pool.Exec(t.Context(), `DELETE FROM events`); err != nil {
		t.Fatal(err)
	}
	f.deliverDue(t.Context(), t, f.worker(f.provider, true))
	row := f.deliveries(t, hook.ID)[0]
	if row.Status != webhooks.StatusFailed {
		t.Fatalf("status = %q, want failed", row.Status)
	}
	if row.LastError == nil || !strings.Contains(*row.LastError, "deleted before delivery") {
		t.Fatalf("last error = %v, want the deleted record", row.LastError)
	}
	if state, _ := f.jobState(t, hook.ID); state != rivertype.JobStateCancelled {
		t.Fatalf("job of a delivery whose record is deleted = %s, want it canceled", state)
	}
}
