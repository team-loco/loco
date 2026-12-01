// Package alerts evaluates the installation's health rules and records an event when an alert fires or resolves,
// which the install webhooks deliver.
package alerts

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/advisorylock"
	chClient "github.com/team-loco/loco/internal/clickhouse"
)

const (
	// LabelName names an alert's rule, as Alertmanager's alertname does.
	LabelName     = "alertname"
	LabelSeverity = "severity"

	statusFiring   = "firing"
	statusResolved = "resolved"
)

// Config holds how long a condition must hold before its alert fires, and each rule's threshold.
type Config struct {
	PendingFor time.Duration
	// CollectorQueuePercent is the fill of a collector's export queue, in percent of its capacity, that alerts.
	CollectorQueuePercent int32
	// PodLimitPercent is a Loco pod's CPU or memory use, in percent of its limit, that alerts.
	PodLimitPercent int32
	// AgentReconnects is how many stream reconnects of one agent within the lookback alert.
	AgentReconnects int32
	// ClickHouseDiskPercent is the share of a ClickHouse disk in use, in percent, that alerts.
	ClickHouseDiskPercent int32
	// PostgresConnectionsPercent is the share of the server's maximum connections open, in percent, that alerts.
	PostgresConnectionsPercent int32
}

// sample is one instance of a rule's condition holding: its labels, besides the rule's own, and its value.
type sample struct {
	labels  map[string]string
	value   float64
	summary string
}

// rule is a condition the evaluator checks; eval returns every instance of it that holds now.
type rule struct {
	name     string
	severity string
	eval     func(ctx context.Context, clusters clusterSet) ([]sample, error)
}

// Evaluator checks the rules and keeps each alert's state.
type Evaluator struct {
	pool       *pgxpool.Pool
	queries    genDb.Querier
	pendingFor time.Duration
	rules      []rule
}

// New evaluates the rules over Postgres and, when clickhouse is not nil, over ClickHouse and the platform
// telemetry stored in it.
func New(pool *pgxpool.Pool, clickhouse *chClient.Client, cfg Config) *Evaluator {
	queries := genDb.New(pool)
	return &Evaluator{
		pool:       pool,
		queries:    queries,
		pendingFor: cfg.PendingFor,
		rules:      rules(queries, clickhouse, cfg),
	}
}

// Run evaluates every rule once at the current time.
func (e *Evaluator) Run(ctx context.Context) error {
	return e.Evaluate(ctx, time.Now())
}

// Evaluate checks every rule at now. An alert starts pending, fires once its condition has held for the pending
// duration, and resolves on the first evaluation that finds its condition gone. A rule that fails to evaluate
// keeps its alerts as they are.
func (e *Evaluator) Evaluate(ctx context.Context, now time.Time) error {
	clusters, err := e.clusterNames(ctx)
	if err != nil {
		return err
	}
	var errs []error
	evaluated := map[string]bool{}
	holding := map[string]alert{}
	for _, r := range e.rules {
		samples, evalErr := r.eval(ctx, clusters)
		if evalErr != nil {
			errs = append(errs, fmt.Errorf("evaluate %s: %w", r.name, evalErr))
			continue
		}
		evaluated[r.name] = true
		for _, s := range samples {
			a := newAlert(r, s)
			holding[a.fingerprint] = a
		}
	}
	err = pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		return e.apply(ctx, genDb.New(tx), holding, evaluated, now)
	})
	return errors.Join(append(errs, err)...)
}

// alert is one instance of a rule, identified by the fingerprint of its labels.
type alert struct {
	fingerprint string
	labels      map[string]string
	value       float64
	summary     string
}

func newAlert(r rule, s sample) alert {
	labels := maps.Clone(s.labels)
	if labels == nil {
		labels = map[string]string{}
	}
	labels[LabelName] = r.name
	labels[LabelSeverity] = r.severity
	return alert{fingerprint: fingerprint(labels), labels: labels, value: s.value, summary: s.summary}
}

// fingerprint is the FNV-1a hash of the sorted labels, as Prometheus fingerprints a label set.
func fingerprint(labels map[string]string) string {
	h := fnv.New64a()
	for _, name := range slices.Sorted(maps.Keys(labels)) {
		h.Write([]byte(name))
		h.Write([]byte{0xff})
		h.Write([]byte(labels[name]))
		h.Write([]byte{0xff})
	}
	return fmt.Sprintf("%016x", h.Sum64())
}

func (e *Evaluator) apply(
	ctx context.Context,
	q *genDb.Queries,
	holding map[string]alert,
	evaluated map[string]bool,
	now time.Time,
) error {
	if err := q.LockAlerts(ctx, advisorylock.InstallAlerts); err != nil {
		return fmt.Errorf("lock alerts: %w", err)
	}
	known, err := q.ListAlerts(ctx)
	if err != nil {
		return fmt.Errorf("list alerts: %w", err)
	}
	for _, row := range known {
		if _, holds := holding[row.Fingerprint]; holds || !evaluated[row.Labels[LabelName]] {
			continue
		}
		if err = q.DeleteAlert(ctx, row.Fingerprint); err != nil {
			return fmt.Errorf("delete alert %s: %w", row.Fingerprint, err)
		}
		if row.State == genDb.AlertStateFiring {
			if err = record(ctx, q, row, statusResolved, now); err != nil {
				return err
			}
		}
	}
	for _, a := range holding {
		row, err := q.ObserveAlert(ctx, genDb.ObserveAlertParams{
			Fingerprint: a.fingerprint, Labels: a.labels, Value: a.value, Summary: a.summary, Now: now,
		})
		if err != nil {
			return fmt.Errorf("observe alert %s: %w", a.fingerprint, err)
		}
		if row.State == genDb.AlertStatePending && now.Sub(row.ActiveAt) >= e.pendingFor {
			if err = q.FireAlert(ctx, genDb.FireAlertParams{Fingerprint: a.fingerprint, Now: &now}); err != nil {
				return fmt.Errorf("fire alert %s: %w", a.fingerprint, err)
			}
			row.FiredAt = &now
			if err = record(ctx, q, row, statusFiring, now); err != nil {
				return err
			}
		}
	}
	return nil
}

// record records alert.firing or alert.resolved for row. Its data is an Alertmanager webhook alert; the
// event's message is the alert's summary.
func record(ctx context.Context, q *genDb.Queries, row genDb.Alert, status string, now time.Time) error {
	eventType := events.AlertFiring
	data := map[string]any{
		"status":      status,
		"labels":      row.Labels,
		"startsAt":    row.FiredAt.UTC().Format(time.RFC3339),
		"fingerprint": row.Fingerprint,
		"value":       row.Value,
	}
	if status == statusResolved {
		eventType = events.AlertResolved
		data["endsAt"] = now.UTC().Format(time.RFC3339)
	}
	err := events.Observe(ctx, q, events.Observation{
		Type:        eventType,
		SubjectType: events.SubjectAlert,
		SubjectID:   &row.ID,
		Message:     row.Summary,
		OccurredAt:  now,
		Data:        data,
	})
	if err != nil {
		return fmt.Errorf("record %s for alert %s: %w", eventType, row.Fingerprint, err)
	}
	return nil
}
