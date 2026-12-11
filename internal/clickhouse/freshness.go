package clickhouse

import (
	"context"
	"fmt"
	"time"

	chdriver "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/ext"
	"github.com/team-loco/loco/internal/systemtenant"
)

const (
	// freshnessClockSkew is how far ahead of the API's clock a stored metric's time may be and still count.
	freshnessClockSkew = 5 * time.Minute
	// freshnessStaleIntervals is how many collection intervals without a new metric make a cluster or collector
	// stale.
	freshnessStaleIntervals = 3
	// collectorWindowIntervals is how many collection intervals of collector metrics are read.
	collectorWindowIntervals = 10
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

// CollectorCluster is a cluster whose collectors CollectorFreshness reads, with the nodes its agent listed.
type CollectorCluster struct {
	ID    string
	Nodes []ListedNode
}

// ListedNode is a node in an agent's latest node list and when it last became Ready.
type ListedNode struct {
	Name       string
	ReadySince time.Time
}

// CollectorFreshness counts one cluster's reporting collectors and names up to collectorNames stale
// collectors and nodes missing a node collector.
type CollectorFreshness struct {
	Reporting, StaleCount, MissingCount int32
	Stale, Missing                      []string
}

const (
	// selfMetric is a gauge every collector sends about itself each collection interval.
	selfMetric = "otelcol_exporter_queue_size"
	// nodeCollector is the service name of the worker chart's node collector DaemonSet.
	nodeCollector  = "node-collector"
	collectorNames = 10
)

// CollectorFreshness reads the collector metrics of each cluster that reports a collection interval, over its
// last ten intervals, ignoring points stamped more than five minutes after now, one row per cluster. The
// interval is the one ClusterFreshness reads. A collector is stale when its newest metric is older than three
// intervals.
// Node collectors count once per node, so a replaced pod is not stale while its node's new pod reports, and a
// quiet one on a node its cluster's agent lists no more is left out. A listed node is missing when it has been
// Ready since before three intervals ago and no node collector on it sent a metric in the window.
func (c *Client) CollectorFreshness(
	ctx context.Context,
	clusters []CollectorCluster,
) (map[string]CollectorFreshness, error) {
	if len(clusters) == 0 {
		return map[string]CollectorFreshness{}, nil
	}
	ctx, err := collectorTables(ctx, clusters)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	horizon := now.Add(freshnessClockSkew)
	args := []any{
		systemtenant.WorkspaceID, horizon,
		now.UnixNano(), collectorWindowIntervals, now.UnixNano(), freshnessStaleIntervals,
		systemtenant.WorkspaceID, selfMetric, horizon,
		nodeCollector, collectorNames, collectorNames,
	}
	rows, err := c.query(ctx, "CollectorFreshness",
		`WITH (SELECT groupArray((ClusterId, toInt64(parseTimeDelta(Latest)*1e9))) FROM (
 SELECT ClusterId, argMax(Interval, Newest) AS Latest
 FROM (SELECT ClusterId, max(TimeUnix) AS Newest, argMax(CollectionInterval, TimeUnix) AS Interval
 FROM otel_metrics_gauge WHERE WorkspaceId=? AND ClusterId IN (SELECT Cluster FROM collector_clusters)
 GROUP BY WorkspaceId, ClusterId, MetricName, Flags, NodeName)
 WHERE Newest<=? AND Interval!='' GROUP BY ClusterId)) AS intervals,
windows AS (
 SELECT c.Cluster AS Cluster, c.Listed AS Listed,
 fromUnixTimestamp64Nano(?-?*x.i.2) AS Since, fromUnixTimestamp64Nano(?-?*x.i.2) AS StaleBefore
 FROM collector_clusters c JOIN (SELECT arrayJoin(intervals) AS i) AS x ON x.i.1=c.Cluster WHERE x.i.2>0),
pods AS (
 SELECT ClusterId, Replica, any(ServiceName) AS Service, argMax(NodeName, TimeUnix) AS Node, max(TimeUnix) AS Newest
 FROM otel_metrics_gauge AS g JOIN windows w ON w.Cluster=g.ClusterId
 WHERE WorkspaceId=? AND MetricName=? AND TimeUnix<=? AND TimeUnix>=(SELECT min(Since) FROM windows)
 AND TimeUnix>=w.Since
 GROUP BY ClusterId, Replica),
collectors AS (
 SELECT ClusterId, Service=? AS OnEachNode, if(OnEachNode, Node, Replica) AS Collector, any(Node) AS OnNode,
 countIf(Newest>=w.StaleBefore) AS Fresh, groupArrayIf(Replica, Newest<w.StaleBefore) AS Quiet,
 OnEachNode AND any(w.Listed) AS NodeListChecked,
 NodeListChecked AND (ClusterId, OnNode) NOT IN (SELECT Cluster, Node FROM collector_nodes) AS Gone
 FROM pods JOIN windows w ON w.Cluster=pods.ClusterId
 GROUP BY ClusterId, Service, Collector),
counts AS (
 SELECT ClusterId, toInt32(sum(Fresh)) AS Reporting, arrayFlatten(groupArrayIf(Quiet, Fresh=0 AND NOT Gone)) AS Stale,
 groupArrayIf(OnNode, OnEachNode) AS Covered
 FROM collectors GROUP BY ClusterId),
listed AS (
 SELECT n.Cluster AS Cluster, groupArray(n.Node) AS Nodes
 FROM collector_nodes n JOIN windows w ON w.Cluster=n.Cluster
 WHERE n.ReadySince<w.StaleBefore
 GROUP BY n.Cluster)
SELECT w.Cluster, c.Reporting, toInt32(length(c.Stale)), arraySlice(arraySort(c.Stale), 1, ?),
 toInt32(length(arrayFilter(n -> NOT has(c.Covered, n), l.Nodes) AS Missing)), arraySlice(arraySort(Missing), 1, ?)
FROM windows w
LEFT JOIN counts c ON c.ClusterId=w.Cluster
LEFT JOIN listed l ON l.Cluster=w.Cluster`,
		args...)
	if err != nil {
		return nil, fmt.Errorf("query collector freshness: %w", err)
	}
	defer rows.Close()
	out := map[string]CollectorFreshness{}
	for rows.Next() {
		var id string
		var f CollectorFreshness
		if err = rows.Scan(&id, &f.Reporting, &f.StaleCount, &f.Stale, &f.MissingCount, &f.Missing); err != nil {
			return nil, fmt.Errorf("scan collector freshness: %w", err)
		}
		out[id] = f
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate collector freshness: %w", err)
	}
	return out, nil
}

func collectorTables(ctx context.Context, clusters []CollectorCluster) (context.Context, error) {
	listing, err := ext.NewTable(
		"collector_clusters",
		ext.Column("Cluster", capacityStringType),
		ext.Column("Listed", "UInt8"),
	)
	if err != nil {
		return nil, err
	}
	nodes, err := ext.NewTable(
		"collector_nodes",
		ext.Column("Cluster", capacityStringType),
		ext.Column("Node", capacityStringType),
		ext.Column("ReadySince", "DateTime64(9)"),
	)
	if err != nil {
		return nil, err
	}
	for _, cluster := range clusters {
		listed := uint8(0)
		if len(cluster.Nodes) > 0 {
			listed = 1
		}
		if err = listing.Append(cluster.ID, listed); err != nil {
			return nil, err
		}
		for _, node := range cluster.Nodes {
			if err = nodes.Append(cluster.ID, node.Name, node.ReadySince); err != nil {
				return nil, err
			}
		}
	}
	return chdriver.Context(ctx, chdriver.WithExternalTable(listing, nodes)), nil
}
