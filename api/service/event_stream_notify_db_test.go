package service

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
)

// notifiedWait bounds a notified delivery; the fixture's fallback poll is an hour.
const notifiedWait = 5 * time.Second

type eventBatch struct {
	events []*eventv1.Event
	cursor string
}

type countedQuery struct {
	genDb.DBTX
	reads atomic.Int64
	read  chan struct{}
}

func (q *countedQuery) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.reads.Add(1)
	select {
	case q.read <- struct{}{}:
	default:
	}
	return q.DBTX.Query(ctx, sql, args...)
}

// openEventStream runs reader's stream for query until the test ends and returns once its listener is registered.
func openEventStream(
	t *testing.T, f *eventFixture, reader eventReader, query events.Query, cursor string,
) <-chan eventBatch {
	t.Helper()
	principal, _ := reqctx.PrincipalFrom(f.owner)
	ctx, cancel := context.WithCancel(streamTestContext(context.Background(), principal))
	batches := make(chan eventBatch, 16)
	opened := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- reader.streamEvents(ctx, query, cursor, eventStream{
			sendHeaders: func() error { close(opened); return nil },
			send: func(entries []*eventv1.Event, next string) error {
				batches <- eventBatch{events: entries, cursor: next}
				return nil
			},
		}, func(context.Context) error { return nil })
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("stream: %v", err)
		}
	})
	select {
	case <-opened:
	case err := <-done:
		t.Fatalf("stream ended before opening: %v", err)
	}
	return batches
}

func observeIn(t *testing.T, f *scopedAuditFixture, workspaceID uuid.UUID, kinds ...string) {
	t.Helper()
	orgID := uuid.MustParse(f.orgID)
	for _, kind := range kinds {
		if err := events.Observe(t.Context(), f.queries, events.Observation{
			Type: kind, OrgID: &orgID, WorkspaceID: &workspaceID,
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func receiveBatch(t *testing.T, batches <-chan eventBatch) eventBatch {
	t.Helper()
	select {
	case batch := <-batches:
		return batch
	case <-time.After(notifiedWait):
		t.Fatalf("no batch within %s", notifiedWait)
		return eventBatch{}
	}
}

// currentCursor publishes the fixture's own records, waits for their notifications and returns the stream cursor
// after them.
func currentCursor(t *testing.T, f *scopedAuditFixture) string {
	t.Helper()
	publishEvents(t, f.pool)
	settleEventNotifications(t, f)
	position, err := f.queries.GetEventStreamPosition(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return eventPosition(position).encode()
}

// settleEventNotifications returns once the events listener has dispatched every notification committed before it;
// Postgres delivers notifications in commit order.
func settleEventNotifications(t *testing.T, f *scopedAuditFixture) {
	t.Helper()
	key := uuid.New()
	marker := f.events.notifier.Listen(key)
	defer marker.Close()
	if _, err := f.pool.Exec(t.Context(), "SELECT pg_notify($1, $2)", events.EventsChannel, key.String()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-marker.Wake():
	case <-time.After(notifiedWait):
		t.Fatalf("marker notification not dispatched within %s", notifiedWait)
	}
}

func workspaceQuery(f *scopedAuditFixture, workspaceID uuid.UUID) events.Query {
	return events.Query{OrgID: uuid.MustParse(f.orgID), WorkspaceID: &workspaceID}
}

func TestEventStreamDeliversAPublishedEventWithoutWaitingForThePoll(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	batches := openEventStream(
		t, f.eventFixture, f.events.eventReader, workspaceQuery(f, f.workspaceID), currentCursor(t, f),
	)
	const rounds = 10
	latencies := make([]time.Duration, 0, rounds)
	for range rounds {
		observeIn(t, f, f.workspaceID, events.BuildCreated)
		published := time.Now()
		publishEvents(t, f.pool)
		batch := receiveBatch(t, batches)
		latencies = append(latencies, time.Since(published))
		if len(batch.events) != 1 {
			t.Fatalf("batch = %v, want the one published event", eventTypes(batch.events))
		}
	}
	slices.Sort(latencies)
	t.Logf("publish-to-delivery latency over %d events: median %s, max %s",
		rounds, latencies[rounds/2], latencies[rounds-1])
}

func TestEventStreamIsNotWokenByAnotherWorkspace(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	otherReader := f.events.eventReader
	counted := &countedQuery{DBTX: f.pool, read: make(chan struct{}, 1)}
	otherReader.db = counted
	cursor := currentCursor(t, f)
	otherQuery := workspaceQuery(f, f.otherWorkspaceID)
	other := openEventStream(t, f.eventFixture, otherReader, otherQuery, cursor)
	select {
	case <-counted.read:
	case <-time.After(notifiedWait):
		t.Fatalf("no first read within %s", notifiedWait)
	}
	otherWake := f.events.notifier.Listen(otherQuery.StreamKey())
	defer otherWake.Close()
	primary := openEventStream(t, f.eventFixture, f.events.eventReader, workspaceQuery(f, f.workspaceID), cursor)

	observeIn(t, f, f.workspaceID, events.BuildCreated)
	publishEvents(t, f.pool)
	receiveBatch(t, primary)
	settleEventNotifications(t, f)
	select {
	case <-otherWake.Wake():
		t.Fatal("a publish in another workspace woke the other workspace's stream key")
	default:
	}
	if reads := counted.reads.Load(); reads != 1 {
		t.Fatalf("other workspace's stream read %d times after a publish elsewhere, want 1", reads)
	}

	observeIn(t, f, f.otherWorkspaceID, events.BuildCreated)
	publishEvents(t, f.pool)
	if batch := receiveBatch(t, other); len(batch.events) != 1 {
		t.Fatalf("other workspace batch = %v, want its one event", eventTypes(batch.events))
	}
}

func TestNotifiedEventStreamKeepsOrderAndResumesFromItsCursor(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	query := workspaceQuery(f, f.workspaceID)
	batches := openEventStream(t, f.eventFixture, f.events.eventReader, query, currentCursor(t, f))

	observeIn(t, f, f.workspaceID, events.BuildCreated, events.BuildStarted)
	publishEvents(t, f.pool)
	first := receiveBatch(t, batches)
	observeIn(t, f, f.workspaceID, events.BuildSucceeded)
	publishEvents(t, f.pool)
	second := receiveBatch(t, batches)

	streamed := append(eventTypes(first.events), eventTypes(second.events)...)
	want := []string{events.BuildCreated, events.BuildStarted, events.BuildSucceeded}
	if !slices.Equal(streamed, want) {
		t.Fatalf("streamed = %v, want %v", streamed, want)
	}
	firstPosition, err := decodeEventPosition(first.cursor)
	if err != nil {
		t.Fatal(err)
	}
	secondPosition, err := decodeEventPosition(second.cursor)
	if err != nil || secondPosition <= firstPosition {
		t.Fatalf("cursors = %d then %d (%v), want increasing", firstPosition, secondPosition, err)
	}

	resumed := openEventStream(t, f.eventFixture, f.events.eventReader, query, first.cursor)
	if batch := receiveBatch(t, resumed); !slices.Equal(eventTypes(batch.events), want[2:]) ||
		batch.cursor != second.cursor {
		t.Fatalf("resumed = %v at %s, want %v at %s", eventTypes(batch.events), batch.cursor, want[2:], second.cursor)
	}
}

// A workspace's audit stream also reads its organization's own records, which name no workspace.
func TestWorkspaceAuditStreamDeliversAnOrganizationRecordWithoutWaitingForThePoll(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	cursor := currentCursor(t, f)
	principal, _ := reqctx.PrincipalFrom(f.owner)
	ctx, cancel := context.WithCancel(streamTestContext(context.Background(), principal))
	records := make(chan []*auditv1.AuditRecord, 4)
	opened := make(chan struct{})
	done := make(chan error, 1)
	orgID := uuid.MustParse(f.orgID)
	query := audit.Query{OrgID: orgID, WorkspaceID: &f.workspaceID}
	go func() {
		done <- f.audit.streamAudit(ctx, cursor, query,
			func(context.Context) error { return nil },
			func() error { close(opened); return nil },
			func(batch []*auditv1.AuditRecord, _ string) error { records <- batch; return nil })
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("stream: %v", err)
		}
	})
	<-opened
	if _, err := f.queries.InsertAuditRecord(t.Context(), genDb.InsertAuditRecordParams{
		Action: audit.MemberAdded, OrgID: &orgID, Outcome: genDb.AuditOutcomeSucceeded,
		PrincipalType: genDb.PrincipalTypeSystem, CredentialType: genDb.CredentialTypeNone,
		Changes: []byte(`{}`), Data: []byte(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	publishEvents(t, f.pool)
	select {
	case batch := <-records:
		if len(batch) != 1 || batch[0].GetAction() != audit.MemberAdded {
			t.Fatalf("batch = %v, want the published record", batch)
		}
	case <-time.After(notifiedWait):
		t.Fatalf("no record within %s", notifiedWait)
	}
}
