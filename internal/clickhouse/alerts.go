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

// QueuesAbove reads each collector pod's newest export queue size over its newest capacity since since, and
// returns the pods whose fullest queue holds at least share of its capacity.
func (c *Client) QueuesAbove(ctx context.Context, since time.Time, share float64) ([]AlertValue, error) {
	b := &positionalBinder{}
	query := fmt.Sprintf(`SELECT ClusterId, PodName, maxIf(Latest, MetricName = 'otelcol_exporter_queue_size')
 / maxIf(Latest, MetricName = 'otelcol_exporter_queue_capacity') AS Fill
 FROM (SELECT ClusterId, PodName, MetricName, argMax(Value, TimeUnix) AS Latest FROM otel_metrics_gauge
 WHERE %s GROUP BY ClusterId, PodName, MetricName, cityHash64(mapSort(Attributes)))
 GROUP BY ClusterId, PodName
 HAVING maxIf(Latest, MetricName = 'otelcol_exporter_queue_capacity') > 0 AND Fill >= %s
 SETTINGS max_execution_time = %d`,
		systemSamples(b, since, "otelcol_exporter_queue_size", "otelcol_exporter_queue_capacity"),
		b.float(share), c.timeoutSeconds())
	return c.alertValues(ctx, "QueuesAbove", query, b.args)
}

// podLimits maps each pod usage PodLimitsAbove reads to the container limit it sums per pod.
var podLimits = map[string]string{podCPU.usage: podCPU.limit, podMemory.usage: podMemory.limit}

// PodLimitsAbove reads each system pod's newest usage of a pod usage metric over its summed container limits since
// since, and returns the pods using at least share of their limit.
func (c *Client) PodLimitsAbove(
	ctx context.Context,
	usage string,
	since time.Time,
	share float64,
) ([]AlertValue, error) {
	limit, ok := podLimits[usage]
	if !ok {
		return nil, fmt.Errorf("%q is not a pod usage metric", usage)
	}
	b := &positionalBinder{}
	usages := systemSamples(b, since, usage)
	limits := systemSamples(b, since, limit)
	query := fmt.Sprintf(`SELECT ClusterId, Pod, Usage / PodLimit AS Share
 FROM (SELECT ClusterId, ResourceAttributes['k8s.pod.uid'] AS PodUID, any(PodName) AS Pod,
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
// previous sample of its series, taken from at most one lookback before since; a value below the previous one
// is a restart and counts whole.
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
 sum(if(AggregationTemporality = 1 OR Value < Previous, Value, Value - Previous)) AS Growth
 FROM (SELECT ClusterId, TimeUnix, Value, AggregationTemporality,
 lagInFrame(Value) OVER Series AS Previous, lagInFrame(TimeUnix) OVER Series AS PreviousTime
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
