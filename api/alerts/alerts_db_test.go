package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
)

const (
	testPendingFor = 5 * time.Minute
	testRule       = "QueueBackingUp"
)

var errUnavailable = errors.New("store unavailable")

// condition is a rule whose instances and failure the test sets between evaluations.
type condition struct {
	samples []sample
	err     error
}

func (c *condition) eval(context.Context, clusterSet) ([]sample, error) {
	return c.samples, c.err
}

type fixture struct {
	pool      *pgxpool.Pool
	evaluator *Evaluator
	hook      uuid.UUID
	start     time.Time
}

func newFixture(t *testing.T, c *condition) *fixture {
	t.Helper()
	pool := dbtest.NewPool(t)
	var hook uuid.UUID
	if err := pool.QueryRow(t.Context(), `
		INSERT INTO webhooks (kind, url, provider, kek_id, wrapped_dek, secret, event_types)
		VALUES ('install', 'https://alerts.example.test', 'transit', 'v1', '\x00', '\x00', $1) RETURNING id`,
		[]string{events.AlertFiring, events.AlertResolved},
	).Scan(&hook); err != nil {
		t.Fatal(err)
	}
	return &fixture{
		pool: pool,
		evaluator: &Evaluator{
			pool:       pool,
			queries:    genDb.New(pool),
			pendingFor: testPendingFor,
			rules:      []rule{{name: testRule, severity: severityWarning, eval: c.eval}},
		},
		hook:  hook,
		start: time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC),
	}
}

// at evaluates the rules the given time after the fixture's start.
func (f *fixture) at(t *testing.T, after time.Duration) error {
	t.Helper()
	return f.evaluator.Evaluate(t.Context(), f.start.Add(after))
}

func (f *fixture) mustAt(t *testing.T, after time.Duration) {
	t.Helper()
	if err := f.at(t, after); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) alerts(t *testing.T) []genDb.Alert {
	t.Helper()
	rows, err := genDb.New(f.pool).ListAlerts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// delivered is each delivery queued for the install webhook, oldest first, with its payload.
func (f *fixture) delivered(t *testing.T) []genDb.GetWebhookDeliveryPayloadRow {
	t.Helper()
	rows, err := f.pool.Query(t.Context(),
		`SELECT id FROM webhook_deliveries WHERE webhook_id = $1 ORDER BY event_seq`, f.hook)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		t.Fatal(err)
	}
	payloads := make([]genDb.GetWebhookDeliveryPayloadRow, len(ids))
	for i, id := range ids {
		if payloads[i], err = genDb.New(f.pool).GetWebhookDeliveryPayload(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	return payloads
}

func (f *fixture) deliveredTypes(t *testing.T) []string {
	t.Helper()
	payloads := f.delivered(t)
	types := make([]string, 0, len(payloads))
	for _, p := range payloads {
		types = append(types, p.Type)
	}
	return types
}

func (f *fixture) queuedJobs(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM river_job WHERE kind = 'webhook_delivery'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func queueSample(cluster string, fill float64) sample {
	return sample{labels: map[string]string{labelCluster: cluster}, value: fill, summary: "queue of " + cluster}
}

func TestAlertFiresAfterThePendingDurationAndResolvesOnce(t *testing.T) {
	c := &condition{samples: []sample{queueSample("us-ca-1", 0.9)}}
	f := newFixture(t, c)

	f.mustAt(t, 0)
	f.mustAt(t, testPendingFor-time.Minute)
	if got := f.alerts(t); len(got) != 1 || got[0].State != genDb.AlertStatePending {
		t.Fatalf("alerts before the pending duration = %+v, want one pending", got)
	}
	if got := f.deliveredTypes(t); len(got) != 0 {
		t.Fatalf("deliveries while pending = %v, want none", got)
	}

	c.samples = []sample{queueSample("us-ca-1", 0.95)}
	f.mustAt(t, testPendingFor)
	f.mustAt(t, testPendingFor+time.Minute)
	f.mustAt(t, testPendingFor+2*time.Minute)
	if got := f.deliveredTypes(t); !slices.Equal(got, []string{events.AlertFiring}) {
		t.Fatalf("deliveries while firing = %v, want one %s", got, events.AlertFiring)
	}
	if got := f.alerts(t); len(got) != 1 || got[0].State != genDb.AlertStateFiring || got[0].Value != 0.95 {
		t.Fatalf("alerts = %+v, want one firing at 0.95", got)
	}

	c.samples = nil
	f.mustAt(t, testPendingFor+3*time.Minute)
	f.mustAt(t, testPendingFor+4*time.Minute)
	if got := f.deliveredTypes(t); !slices.Equal(got, []string{events.AlertFiring, events.AlertResolved}) {
		t.Fatalf("deliveries = %v, want %s then %s", got, events.AlertFiring, events.AlertResolved)
	}
	if got := f.alerts(t); len(got) != 0 {
		t.Fatalf("alerts after resolving = %+v, want none", got)
	}
	if jobs := f.queuedJobs(t); jobs != 2 {
		t.Fatalf("delivery jobs = %d, want 2", jobs)
	}

	payloads := f.delivered(t)
	firingSubject, resolvedSubject := payloads[0].SubjectID, payloads[1].SubjectID
	if firingSubject == nil || resolvedSubject == nil || *firingSubject != *resolvedSubject {
		t.Errorf("firing and resolved subjects = %v and %v, want the same alert", firingSubject, resolvedSubject)
	}
	if payloads[1].Message != "queue of us-ca-1" {
		t.Errorf("message = %q, want the alert's summary", payloads[1].Message)
	}
	var firing, resolved map[string]any
	if err := json.Unmarshal(payloads[0].Data, &firing); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(payloads[1].Data, &resolved); err != nil {
		t.Fatal(err)
	}
	wantStart := f.start.Add(testPendingFor).Format(time.RFC3339)
	wantLabels := map[string]any{LabelName: testRule, LabelSeverity: severityWarning, labelCluster: "us-ca-1"}
	for name, got := range map[string]map[string]any{"firing": firing, "resolved": resolved} {
		if got["startsAt"] != wantStart {
			t.Errorf("%s startsAt = %v, want %s", name, got["startsAt"], wantStart)
		}
		labels, ok := got["labels"].(map[string]any)
		if !ok {
			t.Fatalf("%s labels = %v, want an object", name, got["labels"])
		}
		if len(labels) != len(wantLabels) {
			t.Errorf("%s labels = %v, want %v", name, labels, wantLabels)
		}
		for key, value := range wantLabels {
			if labels[key] != value {
				t.Errorf("%s label %s = %v, want %v", name, key, labels[key], value)
			}
		}
		if got["fingerprint"] != firing["fingerprint"] || got["fingerprint"] == "" {
			t.Errorf("%s fingerprint = %v, want the firing alert's", name, got["fingerprint"])
		}
	}
	if firing["status"] != statusFiring || resolved["status"] != statusResolved {
		t.Errorf("statuses = %v and %v, want firing then resolved", firing["status"], resolved["status"])
	}
	if _, ok := firing["endsAt"]; ok {
		t.Errorf("firing alert has endsAt %v", firing["endsAt"])
	}
	if want := f.start.Add(testPendingFor + 3*time.Minute).Format(time.RFC3339); resolved["endsAt"] != want {
		t.Errorf("resolved endsAt = %v, want %s", resolved["endsAt"], want)
	}
}

func TestEachLabelSetIsItsOwnAlert(t *testing.T) {
	c := &condition{samples: []sample{queueSample("us-ca-1", 0.9), queueSample("de-he-1", 0.9)}}
	f := newFixture(t, c)
	f.mustAt(t, 0)
	c.samples = c.samples[:1]
	f.mustAt(t, testPendingFor)

	got := f.alerts(t)
	if len(got) != 1 || got[0].Labels[labelCluster] != "us-ca-1" || got[0].State != genDb.AlertStateFiring {
		t.Fatalf("alerts = %+v, want only us-ca-1 firing", got)
	}
	if types := f.deliveredTypes(t); !slices.Equal(types, []string{events.AlertFiring}) {
		t.Fatalf("deliveries = %v, want one %s", types, events.AlertFiring)
	}
}

func TestAConditionThatClearsWhilePendingSendsNothing(t *testing.T) {
	c := &condition{samples: []sample{queueSample("us-ca-1", 0.9)}}
	f := newFixture(t, c)
	f.mustAt(t, 0)
	c.samples = nil
	f.mustAt(t, time.Minute)
	c.samples = []sample{queueSample("us-ca-1", 0.9)}
	f.mustAt(t, 2*time.Minute)
	f.mustAt(t, testPendingFor)

	got := f.alerts(t)
	if len(got) != 1 || got[0].State != genDb.AlertStatePending || !got[0].ActiveAt.Equal(f.start.Add(2*time.Minute)) {
		t.Fatalf("alerts = %+v, want one pending since the condition returned", got)
	}
	if types := f.deliveredTypes(t); len(types) != 0 {
		t.Fatalf("deliveries = %v, want none", types)
	}
}

func TestARuleThatFailsKeepsItsAlertFiring(t *testing.T) {
	c := &condition{samples: []sample{queueSample("us-ca-1", 0.9)}}
	f := newFixture(t, c)
	f.mustAt(t, 0)
	f.mustAt(t, testPendingFor)

	c.samples, c.err = nil, errUnavailable
	if err := f.at(t, testPendingFor+time.Minute); !errors.Is(err, errUnavailable) {
		t.Fatalf("Evaluate = %v, want %v", err, errUnavailable)
	}
	if got := f.alerts(t); len(got) != 1 || got[0].State != genDb.AlertStateFiring {
		t.Fatalf("alerts after a failed evaluation = %+v, want one firing", got)
	}
	if types := f.deliveredTypes(t); !slices.Equal(types, []string{events.AlertFiring}) {
		t.Fatalf("deliveries = %v, want only %s", types, events.AlertFiring)
	}
}

func TestPostgresConnectionsHoldAtTheThreshold(t *testing.T) {
	queries := genDb.New(dbtest.NewPool(t))
	samples, err := postgresConnections(queries, 1)(t.Context(), clusterSet{})
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 1 || samples[0].value <= 0 {
		t.Fatalf("samples at a 1%% threshold = %+v, want one with the open share", samples)
	}
	if samples, err = postgresConnections(queries, percent)(t.Context(), clusterSet{}); err != nil {
		t.Fatal(err)
	}
	if len(samples) != 0 {
		t.Fatalf("samples at a 100%% threshold = %+v, want none", samples)
	}
}
