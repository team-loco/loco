package alerts

import (
	"context"
	"fmt"
	"slices"
	"time"

	genDb "github.com/team-loco/loco/api/gen/db"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/systemtenant"
)

const (
	severityWarning  = "warning"
	severityCritical = "critical"

	labelCluster  = "cluster"
	labelPod      = "pod"
	labelResource = "resource"
	labelDisk     = "disk"
	labelServer   = "server"
	labelPool     = "pool"

	telemetryStale = "TelemetryStale"
	// staleFleet is how many stale clusters make one fleet-wide TelemetryStale alert instead of one per cluster.
	staleFleet = 3

	percent = 100
)

// clusterSet is every registered cluster, by ID.
type clusterSet struct {
	rows  []genDb.ListAdminClustersRow
	names map[string]string
}

func (e *Evaluator) clusterNames(ctx context.Context) (clusterSet, error) {
	rows, err := e.queries.ListAdminClusters(ctx)
	if err != nil {
		return clusterSet{}, fmt.Errorf("list clusters: %w", err)
	}
	names := map[string]string{systemtenant.ControlPlaneClusterID: "control plane"}
	for _, row := range rows {
		names[row.ID.String()] = row.Name
	}
	return clusterSet{rows: rows, names: names}, nil
}

// name is a cluster's registered name, or its ID when it has none.
func (c clusterSet) name(id string) string {
	if name, ok := c.names[id]; ok {
		return name
	}
	return id
}

// silent reports whether the cluster is registered and its agent stopped reporting.
func (c clusterSet) silent(id string) bool {
	return slices.ContainsFunc(c.rows, func(row genDb.ListAdminClustersRow) bool {
		return row.ID.String() == id && row.RemovedAt == nil && row.SilentSince != nil
	})
}

// stale is the clusters TelemetryStale found, or every cluster when it fired fleet-wide.
type stale struct {
	fleet    bool
	clusters map[string]bool
}

func staleClusters(results []result) stale {
	s := stale{clusters: map[string]bool{}}
	for _, r := range results {
		if r.rule.name != telemetryStale {
			continue
		}
		// Without knowing which clusters are stale, no telemetry alert resolves.
		s.fleet = s.fleet || r.err != nil
		for _, sample := range r.samples {
			cluster, ok := sample.labels[labelCluster]
			s.fleet = s.fleet || !ok
			s.clusters[cluster] = true
		}
	}
	return s
}

func (s stale) covers(cluster string) bool {
	return s.fleet || s.clusters[cluster]
}

func (e *Evaluator) ruleList() []rule {
	postgres := rule{name: "PostgresConnectionsNearMax", severity: severityCritical, eval: e.postgresConnections}
	rules := append([]rule{postgres}, e.storageRules()...)
	if e.clickhouse == nil {
		return rules
	}
	rules = append(rules, []rule{
		{name: "ClickHouseDiskNearFull", severity: severityCritical, eval: e.clickhouseDisks},
		{name: "ClickHouseInsertsFailing", severity: severityWarning, eval: e.failedInserts},
		// Its own per-cluster alerts stay while it fires fleet-wide.
		{name: telemetryStale, severity: severityWarning, telemetry: true, eval: e.telemetryStale},
		{name: "CollectorQueueBackingUp", severity: severityWarning, telemetry: true, eval: e.collectorQueues},
		{name: "ServiceNearLimit", severity: severityWarning, telemetry: true, eval: e.podLimits},
		{name: "ObjectStoreDown", severity: severityCritical, telemetry: true, eval: e.objectStoresDown},
		{name: "ObjectStoreDegraded", severity: severityWarning, telemetry: true, eval: e.objectStoresDegraded},
		{name: "ObjectStoreNearFull", severity: severityCritical, telemetry: true, eval: e.objectStoresNearFull},
	}...)
	return append(rules, e.counterRules()...)
}

func (e *Evaluator) postgresConnections(ctx context.Context, _ evaluation) ([]sample, error) {
	stats, err := e.queries.GetDatabaseStats(ctx)
	if err != nil {
		return nil, fmt.Errorf("read postgres stats: %w", err)
	}
	share := float64(stats.Connections) / float64(stats.MaxConnections)
	if share*percent < float64(e.cfg.PostgresConnectionsPercent) {
		return nil, nil
	}
	return []sample{{
		value:   share,
		summary: fmt.Sprintf("PostgreSQL has %d of its %d connections open", stats.Connections, stats.MaxConnections),
	}}, nil
}

func (e *Evaluator) clickhouseDisks(ctx context.Context, _ evaluation) ([]sample, error) {
	health, err := e.clickhouse.Health(ctx)
	if err != nil {
		return nil, err
	}
	var samples []sample
	for _, disk := range health.Disks {
		share := float64(disk.UsedBytes) / float64(disk.UsedBytes+disk.FreeBytes)
		if share*percent < float64(e.cfg.ClickHouseDiskPercent) {
			continue
		}
		samples = append(samples, sample{
			labels:  map[string]string{labelDisk: disk.Name},
			value:   share,
			summary: fmt.Sprintf("ClickHouse disk %s is %.0f%% full", disk.Name, share*percent),
		})
	}
	return samples, nil
}

func (e *Evaluator) failedInserts(ctx context.Context, ev evaluation) ([]sample, error) {
	failed, err := e.clickhouse.FailedInserts(ctx, ev.now.Add(-lookback))
	if err != nil || failed == 0 {
		return nil, err
	}
	return []sample{{
		value:   float64(failed),
		summary: fmt.Sprintf("ClickHouse failed %d inserts in the last %s", failed, lookbackMinutes),
	}}, nil
}

// telemetryStale holds for each cluster, and the control plane, whose system telemetry stopped arriving, or once
// for the whole installation when more than staleFleet clusters did.
func (e *Evaluator) telemetryStale(ctx context.Context, ev evaluation) ([]sample, error) {
	latest, err := e.clickhouse.ClusterFreshness(ctx, "")
	if err != nil {
		return nil, err
	}
	ids := []string{systemtenant.ControlPlaneClusterID}
	for _, row := range ev.clusters.rows {
		if row.RemovedAt == nil {
			ids = append(ids, row.ID.String())
		}
	}
	var samples []sample
	for _, id := range ids {
		freshness, ok := latest[id]
		if !ok || !freshness.Stale(ev.now) {
			continue
		}
		samples = append(samples, sample{
			labels: map[string]string{labelCluster: id},
			value:  ev.now.Sub(freshness.At).Seconds(),
			summary: fmt.Sprintf("Loco has stored no telemetry from cluster %s since %s",
				ev.clusters.name(id), freshness.At.UTC().Format(time.RFC3339)),
		})
	}
	if len(samples) <= staleFleet {
		return samples, nil
	}
	return []sample{{
		value:   float64(len(samples)),
		summary: fmt.Sprintf("Loco has stored no recent telemetry from %d clusters", len(samples)),
	}}, nil
}

func (e *Evaluator) collectorQueues(ctx context.Context, ev evaluation) ([]sample, error) {
	queues, err := e.clickhouse.QueuesAbove(ctx, ev.now.Add(-lookback), share(e.cfg.CollectorQueuePercent))
	if err != nil {
		return nil, err
	}
	samples := make([]sample, len(queues))
	for i, q := range queues {
		samples[i] = sample{
			labels: map[string]string{labelCluster: q.Cluster, labelPod: q.Pod},
			value:  q.Value,
			summary: fmt.Sprintf("Collector %s in cluster %s has its export queue %.0f%% full",
				q.Pod, ev.clusters.name(q.Cluster), q.Value*percent),
		}
	}
	return samples, nil
}

func (e *Evaluator) podLimits(ctx context.Context, ev evaluation) ([]sample, error) {
	var samples []sample
	for _, resource := range []string{chClient.PodCPU, chClient.PodMemory} {
		pods, err := e.clickhouse.PodLimitsAbove(
			ctx,
			resource,
			ev.now.Add(-lookback),
			share(e.cfg.PodLimitPercent),
		)
		if err != nil {
			return nil, err
		}
		for _, pod := range pods {
			samples = append(samples, sample{
				labels: map[string]string{labelCluster: pod.Cluster, labelPod: pod.Pod, labelResource: resource},
				value:  pod.Value,
				summary: fmt.Sprintf("Pod %s in cluster %s uses %.0f%% of its %s limit",
					pod.Pod, ev.clusters.name(pod.Cluster), pod.Value*percent, resource),
			})
		}
	}
	return samples, nil
}

// counterRules alert on clusters whose counters grew by at least their threshold within the lookback.
func (e *Evaluator) counterRules() []rule {
	counters := []struct {
		name    string
		metrics []string
		least   int32
		// summary formats the cluster's name, the growth and the lookback.
		summary string
	}{
		{
			name: "CollectorExportFailing",
			metrics: []string{
				"otelcol_exporter_send_failed_log_records",
				"otelcol_exporter_send_failed_spans",
				"otelcol_exporter_send_failed_metric_points",
			},
			least:   1,
			summary: "Collectors in cluster %s dropped %.0f records they failed to export in the last %s",
		},
		{
			name:    "IngestRefused",
			metrics: []string{"loco.ingest.failed_requests"},
			least:   1,
			summary: "The observability proxy refused export requests from cluster %s %.0f times in the last %s",
		},
		{
			name:    "AgentReconnecting",
			metrics: []string{"loco.agent.sync.reconnects"},
			least:   e.cfg.AgentReconnects,
			summary: "The agent of cluster %s reconnected %.0f times in the last %s",
		},
	}
	rules := make([]rule, len(counters))
	for i, c := range counters {
		rules[i] = rule{name: c.name, severity: severityWarning, telemetry: true,
			eval: func(ctx context.Context, ev evaluation) ([]sample, error) {
				grown, err := e.clickhouse.IncreasesAbove(
					ctx, c.metrics, ev.now.Add(-lookback), ev.now, lookback, float64(c.least),
				)
				if err != nil {
					return nil, err
				}
				samples := make([]sample, len(grown))
				for j, g := range grown {
					samples[j] = sample{
						labels:  map[string]string{labelCluster: g.Cluster},
						value:   g.Value,
						summary: fmt.Sprintf(c.summary, ev.clusters.name(g.Cluster), g.Value, lookbackMinutes),
					}
				}
				return samples, nil
			}}
	}
	return rules
}

// lookbackMinutes names the lookback in minutes, as the summaries say it.
var lookbackMinutes = fmt.Sprintf("%.0f minutes", lookback.Minutes())

// share turns a percentage threshold into the share of 1 the queries compare.
func share(threshold int32) float64 {
	return float64(threshold) / percent
}
