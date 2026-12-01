package events_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"

	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/api/pkg/tracingtest"
	"github.com/team-loco/loco/api/reqctx"
)

const ownerEmail = "owner@acme.test"

func TestObserveFillsProducerScopeAndRequest(t *testing.T) {
	pool := dbtest.NewPool(t)
	q := genDb.New(pool)
	ctx := t.Context()

	owner, err := q.CreateUser(ctx, genDb.CreateUserParams{Email: ownerEmail})
	if err != nil {
		t.Fatalf("user: %v", err)
	}
	org, err := q.CreateOrganization(ctx, genDb.CreateOrganizationParams{Name: "acme", CreatedBy: new(owner.ID)})
	if err != nil {
		t.Fatalf("org: %v", err)
	}
	var wsID uuid.UUID
	if scanErr := pool.QueryRow(ctx,
		"INSERT INTO workspaces (org_id, name, created_by) VALUES ($1, 'default', $2) RETURNING id",
		org.ID, owner.ID).Scan(&wsID); scanErr != nil {
		t.Fatalf("workspace: %v", scanErr)
	}

	reqCtx := reqctx.WithPrincipal(ctx, reqctx.Principal{
		Entity:    genDb.Entity{Type: genDb.EntityTypeUser, ID: owner.ID},
		ActorType: genDb.DeploymentActorTypeUser,
		ActorID:   owner.ID,
	})
	reqCtx = reqctx.WithRequest(reqCtx, reqctx.Request{ID: "req-1"})
	if recordErr := events.Observe(reqCtx, q, events.Observation{
		Type:        events.BuildCreated,
		WorkspaceID: new(wsID),
		SubjectType: events.SubjectBuild,
		SubjectID:   new(uuid.New()),
		Data:        map[string]any{"name": "staging"},
	}); recordErr != nil {
		t.Fatalf("record: %v", recordErr)
	}
	cluster := uuid.New()
	observedAt := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	agentCtx := events.WithProducer(ctx, events.Producer{Type: genDb.ProducerTypeAgent, ID: &cluster})
	if recordErr := events.Observe(agentCtx, q, events.Observation{
		Type: events.ResourceDegraded, Reason: "restarting", Message: "container exited with code 42",
		OccurredAt: observedAt,
	}); recordErr != nil {
		t.Fatalf("record agent event: %v", recordErr)
	}
	builder := events.Producer{Type: genDb.ProducerTypeBuilder, ID: &cluster}
	if recordErr := events.Observe(
		agentCtx,
		q,
		events.Observation{Type: events.BuildFailed, Producer: &builder},
	); recordErr != nil {
		t.Fatalf("record builder event: %v", recordErr)
	}

	rows, err := events.List(ctx, pool, events.Query{OrgID: org.ID, Limit: 10})
	if err != nil || len(rows) != 1 {
		t.Fatalf("org events = %d (%v)", len(rows), err)
	}
	ev := rows[0].Event
	if ev.ProducerType != genDb.ProducerTypeApi || ev.ProducerID != nil {
		t.Fatalf("producer = %s %v, want the API", ev.ProducerType, ev.ProducerID)
	}
	if ev.RequestID == nil || *ev.RequestID != "req-1" || ev.WorkspaceID == nil || *ev.WorkspaceID != wsID {
		t.Fatalf("event = %+v", ev)
	}
	var data map[string]any
	if jsonErr := json.Unmarshal(ev.Data, &data); jsonErr != nil || data["name"] != "staging" {
		t.Fatalf("data = %s (%v)", ev.Data, jsonErr)
	}

	all := dbtest.Events(t, pool)
	if len(all) != 3 || all[0].Seq >= all[1].Seq {
		t.Fatalf("recorded events = %+v", all)
	}
	degraded, failed := all[1], all[2]
	type observed struct {
		Producer        genDb.ProducerType
		Cluster         uuid.UUID
		Reason, Message string
	}
	got := observed{degraded.ProducerType, *degraded.ProducerID, degraded.Reason, degraded.Message}
	want := observed{genDb.ProducerTypeAgent, cluster, "restarting", "container exited with code 42"}
	if got != want {
		t.Fatalf("agent event = %+v, want %+v", got, want)
	}
	if !degraded.OccurredAt.Equal(observedAt) || !degraded.RecordedAt.After(observedAt) {
		t.Fatalf("agent event observed %s, recorded %s, want observed at %s and recorded after",
			degraded.OccurredAt, degraded.RecordedAt, observedAt)
	}
	if failed.ProducerType != genDb.ProducerTypeBuilder || *failed.ProducerID != cluster {
		t.Fatalf("builder event = %+v, want the builder named over the stream's agent", failed)
	}
}

func TestEventsAreAppendOnlyAndRetentionDeletesPublished(t *testing.T) {
	pool := dbtest.NewPool(t)
	q := genDb.New(pool)
	ctx := t.Context()
	for _, kind := range []string{events.BuildCreated, events.BuildStarted, events.BuildFailed} {
		if err := events.Observe(ctx, q, events.Observation{Type: kind}); err != nil {
			t.Fatal(err)
		}
	}
	if _, updateErr := pool.Exec(ctx, "UPDATE events SET type = 'tampered'"); updateErr == nil {
		t.Fatal("events could be updated")
	}

	deleted, err := q.DeleteEventsBefore(
		ctx,
		genDb.DeleteEventsBeforeParams{Cutoff: time.Now().Add(time.Minute), BatchSize: 10},
	)
	if err != nil || deleted != 0 {
		t.Fatalf("unpublished deleted %d (%v)", deleted, err)
	}
	if publishErr := events.Publish(ctx, pool); publishErr != nil {
		t.Fatal(publishErr)
	}
	deleted, err = q.DeleteEventsBefore(ctx, genDb.DeleteEventsBeforeParams{
		Cutoff:    time.Now().Add(time.Minute),
		BatchSize: 1,
	})
	if err != nil || deleted != 1 {
		t.Fatalf("one batch deleted %d (%v)", deleted, err)
	}
	deleted, err = q.DeleteEventsBefore(ctx, genDb.DeleteEventsBeforeParams{
		Cutoff:    time.Now().Add(time.Minute),
		BatchSize: 10,
	})
	if err != nil || deleted != 2 {
		t.Fatalf("retention deleted %d (%v)", deleted, err)
	}
}

func TestObserveStoresTheCallersTraceparent(t *testing.T) {
	tracingtest.Record(t)
	pool := dbtest.NewPool(t)
	q := genDb.New(pool)
	traced := tracingtest.StartParent(t)
	if err := events.Observe(
		traced,
		q,
		events.Observation{Type: events.ClusterSilent},
	); err != nil {
		t.Fatalf("record traced event: %v", err)
	}
	if err := events.Observe(
		t.Context(),
		q,
		events.Observation{Type: events.ClusterRecovered},
	); err != nil {
		t.Fatalf("record untraced event: %v", err)
	}
	stored := map[string]*string{}
	rows, err := pool.Query(t.Context(), "SELECT type, traceparent FROM events")
	if err != nil {
		t.Fatalf("query events: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var eventType string
		var traceparent *string
		if scanErr := rows.Scan(&eventType, &traceparent); scanErr != nil {
			t.Fatalf("scan: %v", scanErr)
		}
		stored[eventType] = traceparent
	}
	want := tracing.Traceparent(traced)
	if got := stored[events.ClusterSilent]; got == nil || *got != want {
		t.Fatalf("traced event traceparent = %v, want %q", got, want)
	}
	if got := stored[events.ClusterRecovered]; got != nil {
		t.Fatalf("untraced event traceparent = %q, want NULL", *got)
	}
}

func TestRetentionSpanIsAChildOfTheJobSpan(t *testing.T) {
	recorder := tracingtest.Record(t)
	pool := dbtest.NewPool(t)
	q := genDb.New(pool)
	job := tracingtest.StartParent(t)
	if err := events.DeleteExpired(job, q, time.Hour); err != nil {
		t.Fatal(err)
	}
	ended := recorder.Ended()
	if len(ended) != 1 || ended[0].Name() != "events.retention" {
		t.Fatalf("ended spans = %d, want the retention span", len(ended))
	}
	if want := trace.SpanContextFromContext(job).SpanID(); ended[0].Parent().SpanID() != want {
		t.Fatalf("retention span parent = %v, want the job span %v", ended[0].Parent().SpanID(), want)
	}
}

func TestDeleteExpiredRemovesEveryBatchAndSparesRecentEvents(t *testing.T) {
	pool := dbtest.NewPool(t)
	q := genDb.New(pool)
	expired := 2*events.RetentionBatchSize + 1
	_, err := pool.Exec(t.Context(), `
		INSERT INTO events (type, producer_type, recorded_at)
		SELECT 'org.created', 'api', now() - interval '2 hours' FROM generate_series(1, $1)`, expired)
	if err != nil {
		t.Fatalf("insert expired events: %v", err)
	}
	_, err = pool.Exec(t.Context(), "INSERT INTO events (type, producer_type) VALUES ('org.created', 'api')")
	if err != nil {
		t.Fatalf("insert recent event: %v", err)
	}
	for range expired/500 + 1 {
		if publishErr := events.Publish(t.Context(), pool); publishErr != nil {
			t.Fatal(publishErr)
		}
	}
	if err = events.DeleteExpired(t.Context(), q, time.Hour); err != nil {
		t.Fatal(err)
	}
	var left int
	if err = pool.QueryRow(t.Context(), "SELECT count(*) FROM events").Scan(&left); err != nil || left != 1 {
		t.Fatalf("events left = %d (%v), want the recent one", left, err)
	}
}

func TestEventRetentionNeverDeletesAuditRecords(t *testing.T) {
	pool := dbtest.NewPool(t)
	q := genDb.New(pool)
	if _, err := pool.Exec(t.Context(), `
		INSERT INTO audit_log (action, principal_type, credential_type, occurred_at)
		VALUES ('org.updated', 'system', 'none', now() - interval '2 hours')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `
		INSERT INTO events (type, producer_type, occurred_at, recorded_at)
		VALUES ('build.failed', 'api', now() - interval '2 hours', now() - interval '2 hours')`); err != nil {
		t.Fatal(err)
	}
	if err := events.Publish(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	if err := events.DeleteExpired(t.Context(), q, time.Hour); err != nil {
		t.Fatal(err)
	}
	var records, remaining int
	if err := pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM audit_log), (SELECT count(*) FROM events)`).
		Scan(&records, &remaining); err != nil {
		t.Fatal(err)
	}
	if records != 1 || remaining != 0 {
		t.Fatalf("audit records = %d, events = %d, want 1 and 0", records, remaining)
	}
}
