package clickhouse

import (
	"context"
	"fmt"
	"time"

	"github.com/team-loco/loco/internal/systemtenant"
)

const (
	// freshnessClockSkew is how far ahead of the API's clock a stored metric's time may be and still count.
	freshnessClockSkew = 5 * time.Minute
	// freshnessStaleIntervals is how many collection intervals without a new metric make a cluster stale.
	freshnessStaleIntervals = 3
)

// Freshness is the newest system gauge stored from one cluster and the collection interval it reported.
type Freshness struct {
	At       time.Time
	Interval time.Duration
}

// Stale reports whether the cluster stored no system gauge for three of its collection intervals before now.
func (f Freshness) Stale(now time.Time) bool {
	return f.Interval > 0 && now.Sub(f.At) > freshnessStaleIntervals*f.Interval
}

// ClusterFreshness reads each cluster's newest system gauge, or only cluster's when it is not empty, ignoring
// gauges stamped more than five minutes after now. The inner query matches the latest_system_node_capacity
// projection.
func (c *Client) ClusterFreshness(ctx context.Context, cluster string) (map[string]Freshness, error) {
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
		append(args, time.Now().Add(freshnessClockSkew))...)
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
