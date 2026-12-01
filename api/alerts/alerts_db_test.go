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
	testCluster    = "us-ca-1"
	testLookback   = 5 * time.Minute
)

var errUnavailable = errors.New("store unavailable")

// condition is a rule whose instances and failure the test sets between evaluations.
type condition struct {
	samples []sample
	err     error
}

func (c *condition) eval(context.Context, evaluation) ([]sample, error) {
	return c.samples, c.err
}

func (c *condition) rule() rule {
	return rule{name: testRule, severity: severityWarning, telemetry: true, eval: c.eval}
}

type fixture struct {
	pool  *pgxpool.Pool
	hook  uuid.UUID
	start time.Time
}

func newFixture(t *testing.T) *fixture {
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
	return &fixture{pool: pool, hook: hook, start: time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)}
}

// evaluator checks rules over the fixture's database, as a new API replica would.
func (f *fixture) evaluator(rules ...rule) *Evaluator {
	return &Evaluator{
		pool:    f.pool,
		queries: genDb.New(f.pool),
		cfg: Config{
			PendingFor:   testPendingFor,
			RuleTimeout:  time.Second,
			ApplyTimeout: 10 * time.Second,
			Lookback:     testLookback,
		},
		rules: rules,
	}
}

// at evaluates the rules the given time after the fixture's start.
func (f *fixture) at(t *testing.T, e *Evaluator, after time.Duration) {
	t.Helper()
	if err := e.Evaluate(t.Context(), f.start.Add(after)); err != nil {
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

func (f *fixture) assertDelivered(t *testing.T, want ...string) {
	t.Helper()
	if got := f.deliveredTypes(t); !slices.Equal(got, want) {
		t.Fatalf("deliveries = %v, want %v", got, want)
	}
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

// staleSamples are TelemetryStale's samples for the clusters given, or its fleet-wide sample without any.
func staleSamples(clusters ...string) []sample {
	if len(clusters) == 0 {
		return []sample{{summary: "fleet"}}
	}
	samples := make([]sample, 0, len(clusters))
	for _, cluster := range clusters {
		samples = append(samples, sample{labels: map[string]string{labelCluster: cluster}})
	}
	return samples
}

// staleRule is a TelemetryStale rule whose result c holds.
func staleRule(c *condition) rule {
	return rule{name: telemetryStale, severity: severityWarning, telemetry: true, eval: c.eval}
}

// staleTelemetry is a TelemetryStale rule that finds the clusters given, or the whole fleet without any.
func staleTelemetry(clusters ...string) rule {
	return staleRule(&condition{samples: staleSamples(clusters...)})
}

func TestAlertFiresAfterThePendingDurationAndResolvesOnce(t *testing.T) {
	f := newFixture(t)
	c := &condition{samples: []sample{queueSample(testCluster, 0.9)}}
	e := f.evaluator(c.rule())

	f.at(t, e, 0)
	f.at(t, e, testPendingFor-time.Minute)
	if got := f.alerts(t); len(got) != 1 || got[0].FiredAt != nil {
		t.Fatalf("alerts before the pending duration = %+v, want one pending", got)
	}
	f.assertDelivered(t)

	c.samples = []sample{queueSample(testCluster, 0.95)}
	for minute := range 3 {
		f.at(t, e, testPendingFor+time.Duration(minute)*time.Minute)
	}
	f.assertDelivered(t, events.AlertFiring)
	if got := f.alerts(t); len(got) != 1 || got[0].FiredAt == nil || got[0].Value != 0.95 {
		t.Fatalf("alerts = %+v, want one firing at 0.95", got)
	}

	c.samples = nil
	gone := testPendingFor + 3*time.Minute
	f.at(t, e, gone)
	f.at(t, e, gone+testPendingFor-time.Minute)
	f.assertDelivered(t, events.AlertFiring)
	f.at(t, e, gone+testPendingFor)
	f.at(t, e, gone+testPendingFor+time.Minute)
	f.assertDelivered(t, events.AlertFiring, events.AlertResolved)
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
	var firing, resolved map[string]any
	if err := json.Unmarshal(payloads[0].Data, &firing); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(payloads[1].Data, &resolved); err != nil {
		t.Fatal(err)
	}
	wantStart := f.start.Add(testPendingFor).Format(time.RFC3339)
	wantLabels := map[string]any{LabelName: testRule, LabelSeverity: severityWarning, labelCluster: testCluster}
	for name, got := range map[string]map[string]any{"firing": firing, "resolved": resolved} {
		if got["startsAt"] != wantStart {
			t.Errorf("%s startsAt = %v, want %s", name, got["startsAt"], wantStart)
		}
		labels, ok := got["labels"].(map[string]any)
		if !ok || len(labels) != len(wantLabels) {
			t.Fatalf("%s labels = %v, want %v", name, got["labels"], wantLabels)
		}
		for key, value := range wantLabels {
			if labels[key] != value {
				t.Errorf("%s label %s = %v, want %v", name, key, labels[key], value)
			}
		}
		annotations, ok := got["annotations"].(map[string]any)
		if !ok || annotations["summary"] != "queue of "+testCluster {
			t.Errorf("%s annotations = %v, want the summary", name, got["annotations"])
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
	if want := f.start.Add(gone + testPendingFor).Format(time.RFC3339); resolved["endsAt"] != want {
		t.Errorf("resolved endsAt = %v, want %s", resolved["endsAt"], want)
	}
}

func TestAFiringAlertWhoseConditionReturnsInTimeKeepsFiring(t *testing.T) {
	f := newFixture(t)
	c := &condition{samples: []sample{queueSample(testCluster, 0.9)}}
	e := f.evaluator(c.rule())
	f.at(t, e, 0)
	f.at(t, e, testPendingFor)
	c.samples = nil
	f.at(t, e, testPendingFor+time.Minute)
	c.samples = []sample{queueSample(testCluster, 0.9)}
	f.at(t, e, testPendingFor+2*time.Minute)
	c.samples = nil
	f.at(t, e, testPendingFor+3*time.Minute)
	f.at(t, e, 2*testPendingFor+2*time.Minute)

	f.assertDelivered(t, events.AlertFiring)
	if got := f.alerts(t); len(got) != 1 || got[0].FiredAt == nil {
		t.Fatalf("alerts = %+v, want one still firing", got)
	}
}

func TestANewEvaluatorDoesNotFireAgain(t *testing.T) {
	f := newFixture(t)
	c := &condition{samples: []sample{queueSample(testCluster, 0.9)}}
	f.at(t, f.evaluator(c.rule()), 0)
	f.at(t, f.evaluator(c.rule()), testPendingFor)
	f.at(t, f.evaluator(c.rule()), testPendingFor+time.Minute)
	f.assertDelivered(t, events.AlertFiring)
}

func TestEachLabelSetIsItsOwnAlert(t *testing.T) {
	f := newFixture(t)
	c := &condition{samples: []sample{queueSample(testCluster, 0.9), queueSample("de-he-1", 0.9)}}
	e := f.evaluator(c.rule())
	f.at(t, e, 0)
	c.samples = c.samples[:1]
	f.at(t, e, testPendingFor)

	got := f.alerts(t)
	if len(got) != 1 || got[0].Labels[labelCluster] != testCluster || got[0].FiredAt == nil {
		t.Fatalf("alerts = %+v, want only %s firing", got, testCluster)
	}
	f.assertDelivered(t, events.AlertFiring)
}

func TestAConditionThatClearsWhilePendingSendsNothing(t *testing.T) {
	f := newFixture(t)
	c := &condition{samples: []sample{queueSample(testCluster, 0.9)}}
	e := f.evaluator(c.rule())
	f.at(t, e, 0)
	c.samples = nil
	f.at(t, e, time.Minute)
	c.samples = []sample{queueSample(testCluster, 0.9)}
	f.at(t, e, 2*time.Minute)
	f.at(t, e, testPendingFor)

	got := f.alerts(t)
	if len(got) != 1 || got[0].FiredAt != nil || !got[0].ActiveAt.Equal(f.start.Add(2*time.Minute)) {
		t.Fatalf("alerts = %+v, want one pending since the condition returned", got)
	}
	f.assertDelivered(t)
}

func TestARuleThatFailsKeepsItsAlertFiring(t *testing.T) {
	f := newFixture(t)
	c := &condition{samples: []sample{queueSample(testCluster, 0.9)}}
	e := f.evaluator(c.rule())
	f.at(t, e, 0)
	f.at(t, e, testPendingFor)

	c.samples, c.err = nil, errUnavailable
	f.at(t, e, testPendingFor+time.Minute)
	f.at(t, e, 3*testPendingFor)
	if got := f.alerts(t); len(got) != 1 || got[0].FiredAt == nil || got[0].AbsentSince != nil {
		t.Fatalf("alerts after failed evaluations = %+v, want one firing", got)
	}
	f.assertDelivered(t, events.AlertFiring)
}

func TestARuleThatHangsDoesNotStopTheOthers(t *testing.T) {
	f := newFixture(t)
	hangs := rule{
		name:     "Hangs",
		severity: severityWarning,
		eval: func(ctx context.Context, _ evaluation) ([]sample, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	c := &condition{samples: []sample{queueSample(testCluster, 0.9)}}
	e := f.evaluator(hangs, c.rule())
	e.cfg.PendingFor = time.Nanosecond
	f.at(t, e, 0)
	f.at(t, e, time.Minute)
	f.assertDelivered(t, events.AlertFiring)
}

func TestAnAlertWhoseRuleIsGoneResolves(t *testing.T) {
	f := newFixture(t)
	c := &condition{samples: []sample{queueSample(testCluster, 0.9)}}
	f.at(t, f.evaluator(c.rule()), 0)
	f.at(t, f.evaluator(c.rule()), testPendingFor)

	without := f.evaluator()
	f.at(t, without, testPendingFor+time.Minute)
	f.at(t, without, 2*testPendingFor+time.Minute)
	f.assertDelivered(t, events.AlertFiring, events.AlertResolved)
}

func TestStaleTelemetryKeepsTheClustersTelemetryAlerts(t *testing.T) {
	cases := map[string]rule{
		"its cluster is stale": staleTelemetry(testCluster),
		"the fleet is stale":   staleTelemetry(),
	}
	for name, stale := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			c := &condition{samples: []sample{queueSample(testCluster, 0.9)}}
			f.at(t, f.evaluator(c.rule()), 0)
			f.at(t, f.evaluator(c.rule()), testPendingFor)

			c.samples = nil
			e := f.evaluator(c.rule(), stale)
			f.at(t, e, testPendingFor+time.Minute)
			f.at(t, e, 3*testPendingFor)
			if got := f.alerts(t); !slices.ContainsFunc(got, func(a genDb.Alert) bool {
				return a.Labels[LabelName] == testRule && a.FiredAt != nil && a.AbsentSince == nil
			}) {
				t.Fatalf("alerts = %+v, want %s still firing", got, testRule)
			}
			if got := f.deliveredTypes(t); slices.Contains(got, events.AlertResolved) {
				t.Fatalf("deliveries = %v, want no %s", got, events.AlertResolved)
			}
		})
	}
}

func TestStaleTelemetryOfAnotherClusterLetsAnAlertResolve(t *testing.T) {
	f := newFixture(t)
	c := &condition{samples: []sample{queueSample(testCluster, 0.9)}}
	f.at(t, f.evaluator(c.rule()), 0)
	f.at(t, f.evaluator(c.rule()), testPendingFor)

	c.samples = nil
	e := f.evaluator(c.rule(), staleTelemetry("de-he-1"))
	f.at(t, e, testPendingFor+time.Minute)
	f.at(t, e, 2*testPendingFor+time.Minute)
	if got := f.deliveredTypes(t); !slices.Contains(got, events.AlertResolved) {
		t.Fatalf("deliveries = %v, want %s", got, events.AlertResolved)
	}
}

func TestCriticalAlertsGradeAsErrors(t *testing.T) {
	f := newFixture(t)
	critical := &condition{samples: []sample{queueSample(testCluster, 0.9)}}
	warning := &condition{samples: []sample{queueSample("de-he-1", 0.9)}}
	e := f.evaluator(
		rule{name: "Critical", severity: severityCritical, eval: critical.eval},
		rule{name: "Warning", severity: severityWarning, eval: warning.eval},
	)
	f.at(t, e, 0)
	f.at(t, e, testPendingFor)

	rows, err := f.pool.Query(t.Context(), `SELECT data->'labels'->>'alertname', event_severity(type, data)
		FROM events WHERE type = $1`, events.AlertFiring)
	if err != nil {
		t.Fatal(err)
	}
	graded := map[string]string{}
	for rows.Next() {
		var name, severity string
		if err = rows.Scan(&name, &severity); err != nil {
			t.Fatal(err)
		}
		graded[name] = severity
	}
	if graded["Critical"] != "error" || graded["Warning"] != "warning" {
		t.Fatalf("severities = %v, want Critical as error and Warning as warning", graded)
	}
}

func TestPostgresConnectionsHoldAtTheThreshold(t *testing.T) {
	f := newFixture(t)
	e := f.evaluator()
	e.cfg.PostgresConnectionsPercent = 1
	samples, err := e.postgresConnections(t.Context(), evaluation{})
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 1 || samples[0].value <= 0 {
		t.Fatalf("samples at a 1%% threshold = %+v, want one with the open share", samples)
	}
	e.cfg.PostgresConnectionsPercent = percent
	if samples, err = e.postgresConnections(t.Context(), evaluation{}); err != nil {
		t.Fatal(err)
	}
	if len(samples) != 0 {
		t.Fatalf("samples at a 100%% threshold = %+v, want none", samples)
	}
}

func TestGoingFleetWideAndBackResolvesOnlyTheFleetAlert(t *testing.T) {
	f := newFixture(t)
	perCluster := []string{"a", "b", "c"}
	stale := &condition{samples: staleSamples(perCluster...)}
	e := f.evaluator(staleRule(stale))
	f.at(t, e, 0)
	f.at(t, e, testPendingFor)

	stale.samples = staleSamples()
	f.at(t, e, testPendingFor+time.Minute)
	f.at(t, e, 2*testPendingFor+time.Minute)
	f.at(t, e, 3*testPendingFor)

	stale.samples = staleSamples(perCluster...)
	f.at(t, e, 3*testPendingFor+time.Minute)
	f.at(t, e, 4*testPendingFor+time.Minute)

	var resolved []map[string]string
	for _, p := range f.delivered(t) {
		var data struct {
			Labels map[string]string `json:"labels"`
		}
		if err := json.Unmarshal(p.Data, &data); err != nil {
			t.Fatal(err)
		}
		if p.Type == events.AlertResolved {
			resolved = append(resolved, data.Labels)
		}
	}
	if len(resolved) != 1 || resolved[0][labelCluster] != "" {
		t.Fatalf("resolved alerts = %v, want only the fleet-wide one", resolved)
	}
	if got := f.alerts(t); len(got) != len(perCluster) {
		t.Fatalf("alerts = %+v, want the %d per-cluster alerts", got, len(perCluster))
	}
}

func TestAPendingAlertEndsWhileItsRuleFails(t *testing.T) {
	f := newFixture(t)
	c := &condition{samples: []sample{queueSample(testCluster, 0.9)}}
	e := f.evaluator(c.rule())
	f.at(t, e, 0)
	c.err = errUnavailable
	f.at(t, e, time.Minute)
	c.err = nil
	f.at(t, e, 2*time.Minute)
	f.at(t, e, testPendingFor)

	got := f.alerts(t)
	if len(got) != 1 || got[0].FiredAt != nil || !got[0].ActiveAt.Equal(f.start.Add(2*time.Minute)) {
		t.Fatalf("alerts = %+v, want one pending since the rule recovered", got)
	}
	f.assertDelivered(t)
}

func TestAPendingAlertEndsWhileItsTelemetryIsStale(t *testing.T) {
	f := newFixture(t)
	c := &condition{samples: []sample{queueSample(testCluster, 0.9)}}
	f.at(t, f.evaluator(c.rule()), 0)
	c.samples = nil
	f.at(t, f.evaluator(c.rule(), staleTelemetry(testCluster)), time.Minute)
	if got := f.alerts(
		t,
	); slices.ContainsFunc(
		got,
		func(a genDb.Alert) bool { return a.Labels[LabelName] == testRule },
	) {
		t.Fatalf("alerts = %+v, want the pending %s gone", got, testRule)
	}
}

func TestAFailedStaleTelemetryRuleHoldsEveryTelemetryAlert(t *testing.T) {
	f := newFixture(t)
	c := &condition{samples: []sample{queueSample(testCluster, 0.9)}}
	f.at(t, f.evaluator(c.rule()), 0)
	f.at(t, f.evaluator(c.rule()), testPendingFor)

	c.samples = nil
	e := f.evaluator(c.rule(), staleRule(&condition{err: errUnavailable}))
	f.at(t, e, testPendingFor+time.Minute)
	f.at(t, e, 3*testPendingFor)
	f.assertDelivered(t, events.AlertFiring)
}
