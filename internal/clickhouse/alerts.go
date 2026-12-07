package clickhouse

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/team-loco/loco/internal/systemtenant"
)

// AlertValue is one cluster's or pod's value of an alert condition over its threshold.
type AlertValue struct {
	Cluster, Pod string
	Value        float64
}

// QueuesAbove reads each collector queue's newest size over its newest capacity since since, a queue being one
// series of data-point attributes, and returns the pods whose fullest queue holds at least share of its capacity.
func (c *Client) QueuesAbove(ctx context.Context, since time.Time, share float64) ([]AlertValue, error) {
	b := &positionalBinder{}
	query := fmt.Sprintf(`SELECT ClusterId, Replica, max(Fill) AS Fullest
 FROM (SELECT ClusterId, Replica,
 argMaxIf(Value, TimeUnix, MetricName = 'otelcol_exporter_queue_size')
 / argMaxIf(Value, TimeUnix, MetricName = 'otelcol_exporter_queue_capacity') AS Fill
 FROM otel_metrics_gauge WHERE %s GROUP BY ClusterId, Replica, cityHash64(mapSort(Attributes))
 HAVING countIf(MetricName = 'otelcol_exporter_queue_capacity') > 0
 AND argMaxIf(Value, TimeUnix, MetricName = 'otelcol_exporter_queue_capacity') > 0)
 GROUP BY ClusterId, Replica HAVING Fullest >= %s
 SETTINGS max_execution_time = %d`,
		systemSamples(b, since, "otelcol_exporter_queue_size", "otelcol_exporter_queue_capacity"),
		b.float(share), c.timeoutSeconds())
	return c.alertValues(ctx, "QueuesAbove", query, b.args)
}

// The pod resources PodLimitsAbove reads.
const (
	PodCPU    = "cpu"
	PodMemory = "memory"
)

// podResources maps each pod resource to its usage and the container limit summed per pod.
var podResources = map[string]podUsage{PodCPU: podCPU, PodMemory: podMemory}

// PodLimitsAbove reads each system pod's newest CPU or memory usage over its summed container limits since since,
// and returns the pods using at least share of their limit.
func (c *Client) PodLimitsAbove(
	ctx context.Context,
	resource string,
	since time.Time,
	share float64,
) ([]AlertValue, error) {
	metrics, ok := podResources[resource]
	if !ok {
		return nil, fmt.Errorf("%q is not a pod resource", resource)
	}
	b := &positionalBinder{}
	usages := systemSamples(b, since, metrics.usage)
	limits := systemSamples(b, since, metrics.limit)
	query := fmt.Sprintf(`SELECT ClusterId, Pod, Usage / PodLimit AS Share
 FROM (SELECT ClusterId, ResourceAttributes['k8s.pod.uid'] AS PodUID, any(Replica) AS Pod,
 argMax(Value, TimeUnix) AS Usage FROM otel_metrics_gauge WHERE %s GROUP BY ClusterId, PodUID) AS Usages
 INNER JOIN (SELECT PodUID, sum(ContainerLimit) AS PodLimit
 FROM (SELECT ResourceAttributes['k8s.pod.uid'] AS PodUID, ResourceAttributes['k8s.container.name'] AS Container,
 argMax(Value, TimeUnix) AS ContainerLimit FROM otel_metrics_gauge WHERE %s GROUP BY PodUID, Container)
 GROUP BY PodUID HAVING PodLimit > 0) AS Limits USING PodUID
 WHERE Share >= %s
 SETTINGS max_execution_time = %d`,
		usages, limits, b.float(share), c.timeoutSeconds())
	return c.alertValues(ctx, "PodLimitsAbove", query, b.args)
}

// IncreasesAbove reads how much the monotonic counters named metrics grew on each cluster in [since, until], and
// returns the clusters whose counters grew by at least total. A cumulative sample counts its growth since the
// previous sample of its series, taken from at most one lookback before since; a value below the previous one or
// a new start time is a restart, and the sample counts whole.
func (c *Client) IncreasesAbove(
	ctx context.Context,
	metrics []string,
	since, until time.Time,
	lookback time.Duration,
	total float64,
) ([]AlertValue, error) {
	b := &positionalBinder{}
	samples := systemSamples(b, since.Add(-lookback), metrics...)
	query := fmt.Sprintf(`SELECT ClusterId, '',
 sum(if(AggregationTemporality = 1 OR Restarted, Value, Value - Previous)) AS Growth
 FROM (SELECT ClusterId, TimeUnix, Value, AggregationTemporality,
 lagInFrame(Value) OVER Series AS Previous, lagInFrame(TimeUnix) OVER Series AS PreviousTime,
 Value < Previous OR StartTimeUnix != lagInFrame(StartTimeUnix) OVER Series AS Restarted
 FROM otel_metrics_sum WHERE %s AND IsMonotonic AND TimeUnix <= fromUnixTimestamp64Nano(%s)
 WINDOW Series AS (PARTITION BY ClusterId, MetricName, cityHash64(mapSort(ResourceAttributes), mapSort(Attributes))
 ORDER BY TimeUnix ROWS BETWEEN 1 PRECEDING AND CURRENT ROW))
 WHERE TimeUnix >= fromUnixTimestamp64Nano(%s) AND (AggregationTemporality = 1 OR PreviousTime > 0)
 GROUP BY ClusterId HAVING Growth >= %s
 SETTINGS max_execution_time = %d`,
		samples, b.num(until.UnixNano()), b.num(since.UnixNano()), b.float(total), c.timeoutSeconds())
	return c.alertValues(ctx, "IncreasesAbove", query, b.args)
}

// systemSamples selects the system tenant's recorded samples of metrics from since on.
func systemSamples(b *positionalBinder, since time.Time, metrics ...string) string {
	// Positional arguments bind in the order the SQL names them.
	workspace := b.str(systemtenant.WorkspaceID)
	names := make([]string, len(metrics))
	for i, metric := range metrics {
		names[i] = b.str(metric)
	}
	return fmt.Sprintf("WorkspaceId = %s AND MetricName IN (%s) AND TimeUnix >= fromUnixTimestamp64Nano(%s) "+
		"AND bitAnd(Flags, %d) = 0",
		workspace, strings.Join(names, ", "), b.num(since.UnixNano()), noRecordedValueFlag)
}

func (c *Client) timeoutSeconds() int {
	return int(c.queryTimeout.Seconds())
}

func (c *Client) alertValues(ctx context.Context, summary, query string, args []any) ([]AlertValue, error) {
	rows, err := c.query(ctx, summary, query, args...)
	if err != nil {
		return nil, fmt.Errorf("clickhouse %s: %w", summary, err)
	}
	defer rows.Close()
	var values []AlertValue
	for rows.Next() {
		var v AlertValue
		if err = rows.Scan(&v.Cluster, &v.Pod, &v.Value); err != nil {
			return nil, fmt.Errorf("scan %s: %w", summary, err)
		}
		values = append(values, v)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate %s: %w", summary, err)
	}
	return values, nil
}
