// Package alerts evaluates the installation's health rules and records an event when an alert fires or resolves,
// which the install webhooks deliver.
package alerts

import (
	"context"
	"fmt"
	"hash/fnv"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/contextcause"
)

const (
	// LabelName names an alert's rule, as Alertmanager's alertname does.
	LabelName     = "alertname"
	LabelSeverity = "severity"

	statusFiring   = "firing"
	statusResolved = "resolved"

	// ruleTimeout bounds one rule's evaluation, and applyTimeout the transaction that records the outcome. Together
	// they stay under the one-minute evaluation interval.
	ruleTimeout  = 20 * time.Second
	applyTimeout = 20 * time.Second
	// lookback is how far back the telemetry rules read, and the window the counter rules count growth in.
	lookback = 5 * time.Minute
)

// Config holds how long a condition must hold before its alert fires, and each rule's threshold.
type Config struct {
	// PendingFor is how long a condition holds before its alert fires, and how long it stays gone before a firing
	// alert resolves.
	PendingFor time.Duration
	// CollectorQueuePercent is the fill of a collector's export queue, in percent of its capacity, that alerts.
	CollectorQueuePercent int32
	// PodLimitPercent is a Loco pod's CPU or memory use, in percent of its limit, that alerts.
	PodLimitPercent int32
	// AgentReconnects is how many stream reconnects of one agent within the lookback alert.
	AgentReconnects int32
	// ClickHouseDiskPercent is the share of a ClickHouse disk in use, in percent, that alerts.
	ClickHouseDiskPercent int32
	// ObjectStorePercent is the share of a cluster's object store in use, in percent, that alerts.
	ObjectStorePercent int32
	// VolumePoolPercent is the share of a server's volume pool in use, in percent, that alerts.
	VolumePoolPercent int32
	// PostgresConnectionsPercent is the share of the server's maximum connections open, in percent, that alerts.
	PostgresConnectionsPercent int32
}

// sample is one instance of a rule's condition holding: its labels, besides the rule's own, and its value.
type sample struct {
	labels  map[string]string
	value   float64
	summary string
	// unknown marks an instance whose condition nothing tells: a firing alert stays, and none starts.
	unknown bool
}

// evaluation is what every rule of one evaluation reads: its time and the registered clusters.
type evaluation struct {
	now      time.Time
	clusters clusterSet
	// storageProblems and objectStores read once, for the first rule that asks.
	storageProblems func() ([]genDb.CountStorageProblemsRow, error)
	objectStores    func() (map[string]chClient.ObjectStore, error)
}

func (e *Evaluator) evaluation(ctx context.Context, now time.Time, clusters clusterSet) evaluation {
	return evaluation{
		now: now, clusters: clusters,
		storageProblems: sync.OnceValues(func() ([]genDb.CountStorageProblemsRow, error) {
			queryCtx, cancel := contextcause.WithTimeout(ctx, e.ruleTimeout, "counting storage problems")
			defer cancel()
			problems := make([]string, len(storageProblemRules))
			for i, r := range storageProblemRules {
				problems[i] = r.problem
			}
			rows, err := e.queries.CountStorageProblems(queryCtx, genDb.CountStorageProblemsParams{
				Problems: problems, MaxCount: maxCounted,
			})
			if err != nil {
				return nil, fmt.Errorf("count storage problems: %w", err)
			}
			return rows, nil
		}),
		objectStores: sync.OnceValues(func() (map[string]chClient.ObjectStore, error) {
			queryCtx, cancel := contextcause.WithTimeout(ctx, e.ruleTimeout, "reading object stores")
			defer cancel()
			return e.clickhouse.ObjectStores(queryCtx, now.Add(-lookback), now.Add(-storeWindow))
		}),
	}
}

// rule is a condition the evaluator checks; eval returns every instance of it that holds.
type rule struct {
	name     string
	severity string
	// telemetry marks a rule over platform telemetry, whose alerts stay while their cluster's telemetry is stale.
	telemetry bool
	// reported marks a rule over what agents report, whose alerts stay while their cluster is silent.
	reported bool
	eval     func(ctx context.Context, ev evaluation) ([]sample, error)
}

// Evaluator checks the rules and keeps each alert's state.
type Evaluator struct {
	pool       *pgxpool.Pool
	queries    *genDb.Queries
	clickhouse *chClient.Client
	cfg        Config
	rules      []rule
	// ruleTimeout is the ruleTimeout constant, shorter in tests of a rule that hangs.
	ruleTimeout time.Duration
}

// New evaluates the rules over Postgres and, when clickhouse is not nil, over ClickHouse and the platform
// telemetry stored in it.
func New(pool *pgxpool.Pool, clickhouse *chClient.Client, cfg Config) *Evaluator {
	e := &Evaluator{
		pool:        pool,
		queries:     genDb.New(pool),
		clickhouse:  clickhouse,
		cfg:         cfg,
		ruleTimeout: ruleTimeout,
	}
	e.rules = e.ruleList()
	return e
}

// Run evaluates every rule once at the current time.
func (e *Evaluator) Run(ctx context.Context) error {
	return e.Evaluate(ctx, time.Now())
}

// Evaluate checks every rule at now, each under its own deadline. An alert starts pending and fires once its
// condition has held for the pending duration; a firing alert resolves once its condition has been gone for the
// pending duration. A rule that fails keeps its alerts as they are and is logged.
func (e *Evaluator) Evaluate(ctx context.Context, now time.Time) error {
	clusters, err := e.clusterNames(ctx)
	if err != nil {
		return err
	}
	results := e.evaluate(ctx, e.evaluation(ctx, now, clusters))
	applyCtx, cancel := contextcause.WithTimeout(
		context.WithoutCancel(ctx),
		applyTimeout,
		"recording alert evaluation",
	)
	defer cancel()
	err = pgx.BeginFunc(applyCtx, e.pool, func(tx pgx.Tx) error {
		return e.apply(applyCtx, genDb.New(tx), results, clusters, now)
	})
	if err != nil {
		return err
	}
	for _, r := range results {
		if r.err != nil {
			slog.ErrorContext(ctx, "alert rule failed", "rule", r.rule.name, "error", r.err)
		}
	}
	return nil
}

// result is one rule's evaluation.
type result struct {
	rule    rule
	samples []sample
	err     error
}

func (e *Evaluator) evaluate(ctx context.Context, ev evaluation) []result {
	results := make([]result, len(e.rules))
	var wg sync.WaitGroup
	for i, r := range e.rules {
		wg.Go(func() {
			ruleCtx, cancel := contextcause.WithTimeout(ctx, e.ruleTimeout, "alert rule evaluation")
			defer cancel()
			samples, err := r.eval(ruleCtx, ev)
			if err != nil {
				err = fmt.Errorf("evaluate %s: %w", r.name, err)
			}
			results[i] = result{rule: r, samples: samples, err: err}
		})
	}
	wg.Wait()
	return results
}

func (e *Evaluator) apply(
	ctx context.Context,
	q *genDb.Queries,
	results []result,
	clusters clusterSet,
	now time.Time,
) error {
	holding := map[string]genDb.ObserveAlertParams{}
	kept, unknown := map[string]bool{}, map[string]bool{}
	rules := map[string]rule{}
	for _, r := range results {
		rules[r.rule.name] = r.rule
		if r.err != nil {
			kept[r.rule.name] = true
			continue
		}
		for _, s := range r.samples {
			if r.rule.reported && clusters.silent(s.labels[labelCluster]) {
				continue
			}
			labels := map[string]string{LabelName: r.rule.name, LabelSeverity: r.rule.severity}
			maps.Copy(labels, s.labels)
			fp := fingerprint(labels)
			if s.unknown {
				unknown[fp] = true
				continue
			}
			holding[fp] = genDb.ObserveAlertParams{
				Fingerprint: fp, Labels: labels, Value: s.value, Summary: s.summary, Now: now,
			}
		}
	}
	stale := staleClusters(results)
	known, err := q.ListAlerts(ctx)
	if err != nil {
		return fmt.Errorf("list alerts: %w", err)
	}
	for _, row := range known {
		name := row.Labels[LabelName]
		_, holds := holding[row.Fingerprint]
		cluster := row.Labels[labelCluster]
		unheard := rules[name].telemetry && stale.covers(cluster) || rules[name].reported && clusters.silent(cluster)
		undecided := kept[name] || unheard || unknown[row.Fingerprint]
		// A firing alert stays while nothing tells whether its condition holds; a pending one ends.
		held := row.FiredAt != nil && undecided
		if holds || held {
			continue
		}
		if err = e.clear(ctx, q, row, now); err != nil {
			return err
		}
	}
	for _, params := range holding {
		row, err := q.ObserveAlert(ctx, params)
		if err != nil {
			return fmt.Errorf("observe alert %s: %w", params.Fingerprint, err)
		}
		if row.FiredAt != nil || now.Sub(row.ActiveAt) < e.cfg.PendingFor {
			continue
		}
		if err = q.FireAlert(ctx, genDb.FireAlertParams{Fingerprint: row.Fingerprint, Now: &now}); err != nil {
			return fmt.Errorf("fire alert %s: %w", row.Fingerprint, err)
		}
		row.FiredAt = &now
		if err = record(ctx, q, row, statusFiring, now); err != nil {
			return err
		}
	}
	return nil
}

// clear handles an alert whose condition no longer holds: a pending alert ends, and a firing alert resolves once
// its condition has been gone for the pending duration.
func (e *Evaluator) clear(ctx context.Context, q *genDb.Queries, row genDb.Alert, now time.Time) error {
	if row.FiredAt != nil && row.AbsentSince == nil {
		if err := q.MarkAlertAbsent(
			ctx,
			genDb.MarkAlertAbsentParams{Fingerprint: row.Fingerprint, Now: &now},
		); err != nil {
			return fmt.Errorf("mark alert %s absent: %w", row.Fingerprint, err)
		}
		return nil
	}
	if row.FiredAt != nil && now.Sub(*row.AbsentSince) < e.cfg.PendingFor {
		return nil
	}
	if err := q.DeleteAlert(ctx, row.Fingerprint); err != nil {
		return fmt.Errorf("delete alert %s: %w", row.Fingerprint, err)
	}
	if row.FiredAt == nil {
		return nil
	}
	return record(ctx, q, row, statusResolved, now)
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

// record records alert.firing, or alert.resolved at now. Its data is an Alertmanager webhook alert; the event's
// message repeats the summary.
func record(ctx context.Context, q *genDb.Queries, row genDb.Alert, status string, now time.Time) error {
	eventType := events.AlertFiring
	data := map[string]any{
		"status":      status,
		"labels":      row.Labels,
		"annotations": map[string]string{"summary": row.Summary},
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
