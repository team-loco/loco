package clickhouse

import (
	"context"
	"fmt"
	"time"

	"github.com/team-loco/loco/internal/systemtenant"
)

// Freshness is the newest system gauge stored from one cluster and the collection interval it reported.
type Freshness struct {
	At       time.Time
	Interval time.Duration
}

// ClusterFreshness reads each cluster's newest system gauge, or only cluster's when it is not empty, ignoring
// gauges stamped more than skew after now. The inner query matches the latest_system_node_capacity projection.
func (c *Client) ClusterFreshness(
	ctx context.Context,
	cluster string,
	skew time.Duration,
) (map[string]Freshness, error) {
	where, args := "WorkspaceId=?", []any{systemtenant.WorkspaceID}
	if cluster != "" {
		where, args = where+" AND ClusterId=?", append(args, cluster)
	}
	rows, err := c.query(ctx, "ClusterFreshness",
		`SELECT ClusterId, max(Newest), argMaxIf(Interval, Newest, Interval != '')
 FROM (SELECT ClusterId, max(TimeUnix) AS Newest, argMax(CollectionInterval, TimeUnix) AS Interval
 FROM otel_metrics_gauge WHERE `+where+`
 GROUP BY WorkspaceId, ClusterId, MetricName, Flags, NodeName)
 WHERE Newest <= ?
 GROUP BY ClusterId`,
		append(args, time.Now().Add(skew))...)
	if err != nil {
		return nil, fmt.Errorf("query cluster freshness: %w", err)
	}
	defer rows.Close()
	latest := map[string]Freshness{}
	for rows.Next() {
		var id, interval string
		var freshness Freshness
		if err = rows.Scan(&id, &freshness.At, &interval); err != nil {
			return nil, fmt.Errorf("scan cluster freshness: %w", err)
		}
		if interval != "" {
			if freshness.Interval, err = time.ParseDuration(interval); err != nil {
				return nil, fmt.Errorf("cluster %s reported collection interval %q: %w", id, interval, err)
			}
		}
		latest[id] = freshness
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate cluster freshness: %w", err)
	}
	return latest, nil
}
