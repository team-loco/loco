package alerts

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	genDb "github.com/team-loco/loco/api/gen/db"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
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

	clusterAttribute = "loco.cluster.id"
	podAttribute     = "k8s.pod.name"

	// lookback is how far back a rule reads platform telemetry: the longest collection interval a cluster reports.
	lookback = 5 * time.Minute
	// gaugeStep is the bucket whose newest value a gauge rule compares.
	gaugeStep = time.Minute
	percent   = 100
	// ruleCount is how many rules evaluate with ClickHouse.
	ruleCount = 10
)

// signals are the signal names the collectors' per-signal metrics end with.
var signals = []string{"log_records", "spans", "metric_points"}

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

func rules(queries genDb.Querier, clickhouse *chClient.Client, cfg Config) []rule {
	list := make([]rule, 0, ruleCount)
	list = append(list,
		rule{name: "AgentDisconnected", severity: severityCritical, eval: agentDisconnected},
		rule{
			name:     "PostgresConnectionsNearMax",
			severity: severityCritical,
			eval:     postgresConnections(queries, cfg.PostgresConnectionsPercent),
		},
	)
	if clickhouse == nil {
		return list
	}
	m := metrics{client: clickhouse}
	return append(
		list,
		rule{
			name:     "CollectorQueueBackingUp",
			severity: severityWarning,
			eval:     m.collectorQueue(cfg.CollectorQueuePercent),
		},
		rule{name: "CollectorExportFailing", severity: severityWarning, eval: m.exportFailures},
		rule{name: "IngestRefused", severity: severityWarning, eval: m.ingestRefused},
		rule{name: "TelemetryStale", severity: severityWarning, eval: telemetryStale(clickhouse)},
		rule{name: "ServiceNearLimit", severity: severityWarning, eval: m.podLimits(cfg.PodLimitPercent)},
		rule{name: "AgentReconnecting", severity: severityWarning, eval: m.agentReconnects(cfg.AgentReconnects)},
		rule{
			name:     "ClickHouseDiskNearFull",
			severity: severityCritical,
			eval:     clickhouseDisks(clickhouse, cfg.ClickHouseDiskPercent),
		},
		rule{name: "ClickHouseInsertsFailing", severity: severityWarning, eval: m.failedInserts},
	)
}

// agentDisconnected holds for each active cluster whose agent has stopped sending heartbeats.
func agentDisconnected(_ context.Context, clusters clusterSet) ([]sample, error) {
	var samples []sample
	for _, row := range clusters.rows {
		if row.RemovedAt != nil || !row.IsActive || row.SilentSince == nil {
			continue
		}
		samples = append(samples, sample{
			labels:  map[string]string{labelCluster: row.ID.String()},
			value:   time.Since(*row.SilentSince).Seconds(),
			summary: fmt.Sprintf("The agent of cluster %s has not reported since %s", row.Name, row.SilentSince.UTC()),
		})
	}
	return samples, nil
}

func postgresConnections(
	queries genDb.Querier,
	threshold int32,
) func(context.Context, clusterSet) ([]sample, error) {
	return func(ctx context.Context, _ clusterSet) ([]sample, error) {
		stats, err := queries.GetDatabaseStats(ctx)
		if err != nil {
			return nil, fmt.Errorf("read postgres stats: %w", err)
		}
		if stats.MaxConnections == 0 {
			return nil, nil
		}
		share := float64(stats.Connections) / float64(stats.MaxConnections)
		if share*percent < float64(threshold) {
			return nil, nil
		}
		return []sample{{
			value: share,
			summary: fmt.Sprintf("PostgreSQL has %d of its %d connections open",
				stats.Connections, stats.MaxConnections),
		}}, nil
	}
}

func telemetryStale(clickhouse *chClient.Client) func(context.Context, clusterSet) ([]sample, error) {
	return func(ctx context.Context, clusters clusterSet) ([]sample, error) {
		latest, err := clickhouse.ClusterFreshness(ctx, "")
		if err != nil {
			return nil, err
		}
		ids := []string{systemtenant.ControlPlaneClusterID}
		for _, row := range clusters.rows {
			if row.RemovedAt == nil {
				ids = append(ids, row.ID.String())
			}
		}
		now := time.Now()
		var samples []sample
		for _, id := range ids {
			freshness, ok := latest[id]
			if !ok || !freshness.Stale(now) {
				continue
			}
			samples = append(samples, sample{
				labels: map[string]string{labelCluster: id},
				value:  now.Sub(freshness.At).Seconds(),
				summary: fmt.Sprintf("Loco has stored no telemetry from cluster %s since %s",
					clusters.name(id), freshness.At.UTC()),
			})
		}
		return samples, nil
	}
}

func clickhouseDisks(clickhouse *chClient.Client, threshold int32) func(context.Context, clusterSet) ([]sample, error) {
	return func(ctx context.Context, _ clusterSet) ([]sample, error) {
		health, err := clickhouse.Health(ctx)
		if err != nil {
			return nil, err
		}
		var samples []sample
		for _, disk := range health.Disks {
			total := disk.UsedBytes + disk.FreeBytes
			if total == 0 {
				continue
			}
			share := float64(disk.UsedBytes) / float64(total)
			if share*percent < float64(threshold) {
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
}

// metrics reads the platform telemetry Loco stores under the system tenant.
type metrics struct {
	client *chClient.Client
}

// series is one group's value of a metric.
type series struct {
	cluster, pod string
	value        float64
}

// latest reads each group's newest bucket of a gauge within the lookback, the bucket's highest value.
func (m metrics) latest(ctx context.Context, metric string, group observabilityv1.MetricGroup) ([]series, error) {
	result, _, _, err := m.read(ctx, metric, "max", group, gaugeStep)
	if err != nil {
		return nil, err
	}
	values := make([]series, 0, len(result))
	for _, s := range result {
		if points := s.GetPoints(); len(points) > 0 {
			values = append(values, newSeries(s, points[len(points)-1].GetValue()))
		}
	}
	return values, nil
}

// increase reads how much each group's counter grew within the lookback.
func (m metrics) increase(ctx context.Context, metric string, group observabilityv1.MetricGroup) ([]series, error) {
	result, start, end, err := m.read(ctx, metric, "rate", group, lookback)
	if err != nil {
		return nil, err
	}
	values := make([]series, 0, len(result))
	for _, s := range result {
		values = append(values, newSeries(s, growth(s.GetPoints(), start, end, lookback)))
	}
	return values, nil
}

// growth turns per-second rates in buckets of step, clipped to [start, end], back into the total increase.
func growth(points []*observabilityv1.MetricPoint, start, end time.Time, step time.Duration) float64 {
	var total float64
	for _, p := range points {
		from, to := p.GetTimestamp().AsTime(), p.GetTimestamp().AsTime().Add(step)
		if from.Before(start) {
			from = start
		}
		if to.After(end) {
			to = end
		}
		total += p.GetValue() * to.Sub(from).Seconds()
	}
	return total
}

func (m metrics) read(
	ctx context.Context,
	metric, aggregation string,
	group observabilityv1.MetricGroup,
	step time.Duration,
) ([]*observabilityv1.MetricSeries, time.Time, time.Time, error) {
	end := time.Now()
	start := end.Add(-lookback)
	result, err := m.client.QueryMetrics(ctx, &observabilityv1.QueryMetricsRequest{
		WorkspaceId:      systemtenant.WorkspaceID,
		StartTime:        timestamppb.New(start),
		EndTime:          timestamppb.New(end),
		MetricName:       metric,
		IntervalSeconds:  int32(step.Seconds()),
		Aggregation:      aggregation,
		CombineResources: true,
		GroupBy:          group,
	})
	if err != nil {
		return nil, start, end, fmt.Errorf("read %s: %w", metric, err)
	}
	return result, start, end, nil
}

func newSeries(s *observabilityv1.MetricSeries, value float64) series {
	return series{cluster: s.GetLabels()[clusterAttribute], pod: s.GetLabels()[podAttribute], value: value}
}

func (m metrics) collectorQueue(threshold int32) func(context.Context, clusterSet) ([]sample, error) {
	return func(ctx context.Context, clusters clusterSet) ([]sample, error) {
		sizes, err := m.latest(ctx, "otelcol_exporter_queue_size", observabilityv1.MetricGroup_METRIC_GROUP_POD)
		if err != nil {
			return nil, err
		}
		capacities, err := m.latest(
			ctx,
			"otelcol_exporter_queue_capacity",
			observabilityv1.MetricGroup_METRIC_GROUP_POD,
		)
		if err != nil {
			return nil, err
		}
		capacity := map[[2]string]float64{}
		for _, c := range capacities {
			capacity[[2]string{c.cluster, c.pod}] = c.value
		}
		var samples []sample
		for _, size := range sizes {
			limit := capacity[[2]string{size.cluster, size.pod}]
			if limit <= 0 || size.value/limit*percent < float64(threshold) {
				continue
			}
			fill := size.value / limit
			samples = append(samples, sample{
				labels: map[string]string{labelCluster: size.cluster, labelPod: size.pod},
				value:  fill,
				summary: fmt.Sprintf("Collector %s in cluster %s has its export queue %.0f%% full",
					size.pod, clusters.name(size.cluster), fill*percent),
			})
		}
		return samples, nil
	}
}

func (m metrics) exportFailures(ctx context.Context, clusters clusterSet) ([]sample, error) {
	failed := map[string]float64{}
	for _, signal := range signals {
		values, err := m.increase(
			ctx,
			"otelcol_exporter_send_failed_"+signal,
			observabilityv1.MetricGroup_METRIC_GROUP_CLUSTER,
		)
		if err != nil {
			return nil, err
		}
		for _, v := range values {
			failed[v.cluster] += v.value
		}
	}
	var samples []sample
	for cluster, count := range failed {
		if count <= 0 {
			continue
		}
		samples = append(samples, sample{
			labels: map[string]string{labelCluster: cluster},
			value:  count,
			summary: fmt.Sprintf("Collectors in cluster %s dropped %.0f records they failed to export",
				clusters.name(cluster), count),
		})
	}
	return samples, nil
}

func (m metrics) ingestRefused(ctx context.Context, clusters clusterSet) ([]sample, error) {
	values, err := m.increase(ctx, "loco.ingest.failed_requests", observabilityv1.MetricGroup_METRIC_GROUP_CLUSTER)
	if err != nil {
		return nil, err
	}
	var samples []sample
	for _, v := range values {
		if v.value <= 0 {
			continue
		}
		samples = append(samples, sample{
			labels: map[string]string{labelCluster: v.cluster},
			value:  v.value,
			summary: fmt.Sprintf("The observability proxy refused %.0f export requests from cluster %s",
				v.value, clusters.name(v.cluster)),
		})
	}
	return samples, nil
}

func (m metrics) podLimits(threshold int32) func(context.Context, clusterSet) ([]sample, error) {
	return func(ctx context.Context, clusters clusterSet) ([]sample, error) {
		var samples []sample
		for resource, metric := range map[string]string{
			"cpu":    "k8s.pod.cpu.limit.utilization",
			"memory": "k8s.pod.memory.limit.utilization",
		} {
			values, err := m.latest(ctx, metric, observabilityv1.MetricGroup_METRIC_GROUP_POD)
			if err != nil {
				return nil, err
			}
			for _, v := range values {
				if v.value*percent < float64(threshold) {
					continue
				}
				samples = append(samples, sample{
					labels: map[string]string{labelCluster: v.cluster, labelPod: v.pod, labelResource: resource},
					value:  v.value,
					summary: fmt.Sprintf("Pod %s in cluster %s uses %.0f%% of its %s limit",
						v.pod, clusters.name(v.cluster), v.value*percent, resource),
				})
			}
		}
		return samples, nil
	}
}

func (m metrics) agentReconnects(threshold int32) func(context.Context, clusterSet) ([]sample, error) {
	return func(ctx context.Context, clusters clusterSet) ([]sample, error) {
		values, err := m.increase(ctx, "loco.agent.sync.reconnects", observabilityv1.MetricGroup_METRIC_GROUP_CLUSTER)
		if err != nil {
			return nil, err
		}
		var samples []sample
		for _, v := range values {
			if v.value < float64(threshold) {
				continue
			}
			samples = append(samples, sample{
				labels: map[string]string{labelCluster: v.cluster},
				value:  v.value,
				summary: fmt.Sprintf("The agent of cluster %s reconnected %.0f times in %s",
					clusters.name(v.cluster), v.value, lookback),
			})
		}
		return samples, nil
	}
}

func (m metrics) failedInserts(ctx context.Context, _ clusterSet) ([]sample, error) {
	values, err := m.increase(
		ctx,
		"loco.clickhouse.inserts.failed",
		observabilityv1.MetricGroup_METRIC_GROUP_UNSPECIFIED,
	)
	if err != nil {
		return nil, err
	}
	var failed float64
	for _, v := range values {
		failed += v.value
	}
	if failed <= 0 {
		return nil, nil
	}
	return []sample{{
		value:   failed,
		summary: fmt.Sprintf("ClickHouse failed %.0f inserts in %s", failed, lookback),
	}}, nil
}
