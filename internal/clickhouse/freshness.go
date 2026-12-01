package clickhouse

import (
	"context"
	"fmt"
	"time"

	"github.com/team-loco/loco/internal/systemtenant"
)

// collectorHeartbeatMetric is the collector metric every collector exports with each reading of its own metrics.
const collectorHeartbeatMetric = "otelcol_exporter_queue_size"

// CollectorFreshness is the newest of one collector pod's own metrics in a range.
type CollectorFreshness struct {
	Cluster, Component, Pod string
	At                      time.Time
}

// ClusterFreshness reads the time of the newest system gauge stored from each cluster, keyed by cluster ID.
func (c *Client) ClusterFreshness(ctx context.Context) (map[string]time.Time, error) {
	rows, err := c.query(ctx, "ClusterFreshness",
		`SELECT ClusterId, max(TimeUnix) FROM otel_metrics_gauge WHERE WorkspaceId=? GROUP BY ClusterId`,
		systemtenant.WorkspaceID)
	if err != nil {
		return nil, fmt.Errorf("query cluster freshness: %w", err)
	}
	defer rows.Close()
	latest := map[string]time.Time{}
	for rows.Next() {
		var cluster string
		var at time.Time
		if err = rows.Scan(&cluster, &at); err != nil {
			return nil, fmt.Errorf("scan cluster freshness: %w", err)
		}
		latest[cluster] = at
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate cluster freshness: %w", err)
	}
	return latest, nil
}

// CollectorFreshness reads, for each collector pod that sent its own metrics between start and end, the newest.
func (c *Client) CollectorFreshness(ctx context.Context, start, end time.Time) ([]CollectorFreshness, error) {
	rows, err := c.query(ctx, "CollectorFreshness",
		`SELECT ClusterId, ServiceName, ResourceAttributes['`+podAttribute+`'] AS Pod, max(TimeUnix)
 FROM otel_metrics_gauge WHERE WorkspaceId=? AND MetricName=? AND TimeUnix BETWEEN ? AND ?
 GROUP BY ClusterId, ServiceName, Pod ORDER BY ClusterId, ServiceName, Pod`,
		systemtenant.WorkspaceID, collectorHeartbeatMetric, start, end)
	if err != nil {
		return nil, fmt.Errorf("query collector freshness: %w", err)
	}
	defer rows.Close()
	var collectors []CollectorFreshness
	for rows.Next() {
		var collector CollectorFreshness
		if err = rows.Scan(&collector.Cluster, &collector.Component, &collector.Pod, &collector.At); err != nil {
			return nil, fmt.Errorf("scan collector freshness: %w", err)
		}
		collectors = append(collectors, collector)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate collector freshness: %w", err)
	}
	return collectors, nil
}
