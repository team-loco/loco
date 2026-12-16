package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/team-loco/loco/internal/capacitymetrics"
	"github.com/team-loco/loco/internal/systemtenant"
)

// CapacityLookback bounds operational current-state reads. Older telemetry remains
// available through the historical metrics API, but is unavailable as current capacity.
const CapacityLookback = 24 * time.Hour

// CapacitySample identifies a complete immutable controller scrape in ClickHouse.
type CapacitySample struct {
	Cluster, Source string
	At              time.Time
	Interval        time.Duration
}

func (s CapacitySample) ID() string  { return s.Source + ":" + strconv.FormatInt(s.At.UnixMilli(), 10) }
func (s CapacitySample) Stale() bool { return time.Since(s.At) > 3*s.Interval }

// CapacityTotals are aggregated from actual pod requests in one complete sample.
type CapacityTotals struct {
	Cluster, Node, Organization, Workspace, Environment, Resource string
	CPU, Memory, BuildCPU, BuildMemory                            int64
	Pods, Resources                                               int32
}

// CapacityScope selects a bounded operational aggregation. Empty IDs retain all observed tenants.
type CapacityGroup string

const (
	CapacityByNode      CapacityGroup = "node"
	CapacityByWorkspace CapacityGroup = "workspace"
	CapacityByResource  CapacityGroup = ResourceField
	// CapacityByNamespace puts the namespace in the resource column, with the workspace its
	// runtime pods belong to. Build pods count in the namespace they run in.
	CapacityByNamespace CapacityGroup = "namespace"
	CapacityByPod       CapacityGroup = "pod"
)

type CapacityScope struct {
	Node, Organization, Workspace, Environment string
	Resources                                  []string
	Workspaces                                 []string
	Group                                      CapacityGroup
}

func (c *Client) CapacityTotals(ctx context.Context, s CapacitySample, scope CapacityScope) ([]CapacityTotals, error) {
	ctx, cancel := c.queryContext(ctx)
	defer cancel()
	return c.capacityTotals(ctx, []CapacitySample{s}, scope)
}

func (c *Client) capacityTotals(
	ctx context.Context,
	samples []CapacitySample,
	scope CapacityScope,
) ([]CapacityTotals, error) {
	if len(samples) == 0 {
		return []CapacityTotals{}, nil
	}
	ctx, err := capacityCohorts(ctx, samples)
	if err != nil {
		return nil, err
	}
	query, args, err := capacityTotalsQuery(scope)
	if err != nil {
		return nil, err
	}
	rows, err := c.query(ctx, "CapacityTotals", query, args...)
	if err != nil {
		return nil, fmt.Errorf("aggregate capacity: %w", err)
	}
	defer rows.Close()
	out := []CapacityTotals{}
	for rows.Next() {
		var row CapacityTotals
		if err = rows.Scan(
			&row.Cluster,
			&row.Node,
			&row.Organization,
			&row.Workspace,
			&row.Environment,
			&row.Resource,
			&row.CPU,
			&row.Memory,
			&row.BuildCPU,
			&row.BuildMemory,
			&row.Pods,
			&row.Resources,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// capacityTotalsQuery aggregates the pods of the cohorts in the capacity_cohorts external table.
func capacityTotalsQuery(scope CapacityScope) (string, []any, error) {
	var dimensions string
	groups := "cluster,node,workspace,resource"
	switch scope.Group {
	case CapacityByNode:
		dimensions = "cluster,node,'' AS organization,'' AS workspace,'' AS environment_id,'' AS resource"
	case CapacityByWorkspace:
		dimensions = "'' AS cluster,'' AS node,any(organization) AS organization,workspace," +
			"'' AS environment_id,'' AS resource"
	case CapacityByResource:
		dimensions = "'' AS cluster,'' AS node,any(organization) AS organization,workspace,'' AS environment_id,resource"
	case CapacityByPod:
		dimensions = `'' AS cluster,'' AS node,any(organization) AS organization,any(workspace) AS workspace,
 '' AS environment_id,concat(any(namespace),'/',any(pod_name)) AS resource`
		groups = "pod"
	case CapacityByNamespace:
		dimensions = "'' AS cluster,'' AS node,anyIf(pods.organization,build='') AS organization," +
			"anyIf(pods.workspace,build='') AS workspace,anyIf(pods.environment,build='') AS environment_id," +
			"namespace AS resource"
		groups = "namespace"
	default:
		return "", nil, errors.New("invalid capacity grouping")
	}
	args := []any{systemtenant.WorkspaceID, capacitymetrics.CPU, capacitymetrics.Memory}
	filters := []string{}
	for _, filter := range []struct{ name, value string }{
		{"node", scope.Node}, {"organization_id", scope.Organization}, {"workspace_id", scope.Workspace},
	} {
		if filter.value != "" {
			filters = append(filters, "Attributes['"+filter.name+"']=?")
			args = append(args, filter.value)
		}
	}
	if scope.Workspaces != nil {
		filters = append(filters, "has(?, Attributes['workspace_id'])")
		args = append(args, scope.Workspaces)
	}
	if scope.Resources != nil {
		filters = append(filters, "has(?, Attributes['resource_id'])")
		args = append(args, scope.Resources)
	}
	where := ""
	if len(filters) > 0 {
		where = " AND " + strings.Join(filters, " AND ")
	}
	// Runtime environment filters do not remove workspace-scoped builds. Return the
	// two amounts separately so callers cannot label build requests as environment usage.
	args = append(args, scope.Environment, scope.Environment)
	query := `WITH pods AS (
 SELECT ClusterId AS cluster,Attributes['pod_uid'] AS pod,any(Attributes['node']) AS node,
any(Attributes['organization_id']) AS organization,
 any(Attributes['workspace_id']) AS workspace,any(Attributes['resource_id']) AS resource,
 any(Attributes['environment_id']) AS environment,any(Attributes['build_id']) AS build,
 any(Attributes['namespace']) AS namespace,any(Attributes['pod']) AS pod_name,
 maxIf(Value,MetricName='` + capacitymetrics.CPU + `') AS cpu,
 maxIf(Value,MetricName='` + capacitymetrics.Memory + `') AS memory
 FROM otel_metrics_gauge WHERE ` + capacityCohortFilter + `
 AND MetricName IN (?,?)` + where + ` GROUP BY cluster,pod
 ) SELECT ` + dimensions + `,toInt64(round(sumIf(cpu,build='' AND (?='' OR environment=?))*1000)) AS runtime_cpu,
 toInt64(sumIf(memory,build='' AND (?='' OR environment=?))) AS runtime_memory,
 toInt64(round(sumIf(cpu,build!='')*1000)) AS build_cpu,toInt64(sumIf(memory,build!='')) AS build_memory,
 toInt32(count()) AS pod_count,
 toInt32(uniqExactIf(tuple(pods.workspace,pods.resource),pods.workspace!='' AND pods.resource!='')) AS resource_count
FROM pods GROUP BY ` + groups
	// Each runtime dimension uses the same environment predicate.
	args = append(args, scope.Environment, scope.Environment)
	return query, args, nil
}

// CapacityRank orders a known set of workspaces or resources by reservation and selects one page.
// Keys without reservations rank as zero; Names break ties.
type CapacityRank struct {
	Keys, Names []string
	Memory      bool
	// Builds adds build reservations to the ordering value.
	Builds        bool
	Ascending     bool
	Limit, Offset int
}

// CapacityRanked returns one page of rank.Keys, ordered by their reservations in samples.
func (c *Client) CapacityRanked(
	ctx context.Context,
	samples []CapacitySample,
	scope CapacityScope,
	rank CapacityRank,
) ([]CapacityTotals, error) {
	ctx, cancel := c.queryContext(ctx)
	defer cancel()
	key := "workspace"
	if scope.Group == CapacityByResource {
		key = ResourceField
	}
	totals, args, err := capacityTotalsQuery(scope)
	if err != nil {
		return nil, err
	}
	cohorts, err := capacityCohorts(ctx, samples)
	if err != nil {
		return nil, err
	}
	metric := "cpu"
	if rank.Memory {
		metric = "memory"
	}
	value := "t.runtime_" + metric
	if rank.Builds {
		value += "+t.build_" + metric
	}
	direction := "DESC"
	if rank.Ascending {
		direction = "ASC"
	}
	query := `SELECT k.1,t.organization,t.runtime_cpu,t.runtime_memory,t.build_cpu,t.build_memory,
 t.pod_count,t.resource_count
FROM (SELECT arrayJoin(arrayZip(CAST(? AS Array(String)),CAST(? AS Array(String)))) AS k) AS keys
LEFT JOIN (` + totals + `) AS t ON t.` + key + `=k.1
ORDER BY ` + value + ` ` + direction + `,k.2,k.1 LIMIT ? OFFSET ?`
	args = append([]any{rank.Keys, rank.Names}, args...)
	args = append(args, rank.Limit, rank.Offset)
	rows, err := c.query(cohorts, "CapacityRanked", query, args...)
	if err != nil {
		return nil, fmt.Errorf("rank capacity: %w", err)
	}
	defer rows.Close()
	out := []CapacityTotals{}
	for rows.Next() {
		var id string
		row := CapacityTotals{Workspace: scope.Workspace}
		if err = rows.Scan(
			&id,
			&row.Organization,
			&row.CPU,
			&row.Memory,
			&row.BuildCPU,
			&row.BuildMemory,
			&row.Pods,
			&row.Resources,
		); err != nil {
			return nil, err
		}
		if key == "resource" {
			row.Resource = id
		} else {
			row.Workspace = id
		}
		out = append(out, row)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

type NodeCapacity struct {
	Name                          string
	RequestedCPU, RequestedMemory int64
	Resources                     int32
	CPU, Memory                   *int64
	Ready                         *bool
	At                            time.Time
	Stale                         bool
}

// nodeCapacities reads one cluster's native node capacity, keyed by node name: every node's, or the
// named node's when name is not empty.
func (c *Client) nodeCapacities(ctx context.Context, cluster, name string) (map[string]NodeCapacity, error) {
	rows, err := c.query(
		ctx,
		"NodeCapacities",
		nativeNodeQuery("(?='' OR NodeName=?)"),
		systemtenant.WorkspaceID,
		cluster,
		name,
		name,
		time.Now().Add(-CapacityLookback),
	)
	if err != nil {
		return nil, fmt.Errorf("query node capacity: %w", err)
	}
	defer rows.Close()
	nodes := map[string]NodeCapacity{}
	for rows.Next() {
		var node, metric, interval string
		var value float64
		var at time.Time
		if err = rows.Scan(&node, &metric, &value, &at, &interval); err != nil {
			return nil, err
		}
		capacity, ok := nodes[node]
		if !ok {
			capacity = NodeCapacity{Name: node}
		}
		if err = capacity.addNative(metric, value, at, interval); err != nil {
			return nil, err
		}
		nodes[node] = capacity
	}
	return nodes, rows.Err()
}

// nativeNodeQuery reads the latest value of each native metric that the nodes matching a filter reported
// within CapacityLookback. It takes the workspace, the cluster, the filter's arguments and the lookback start.
func nativeNodeQuery(nodes string) string {
	return `SELECT NodeName,MetricName,argMax(Value,TimeUnix) AS Latest,max(TimeUnix) AS At,
 argMax(CollectionInterval,TimeUnix) AS Every
 FROM otel_metrics_gauge WHERE WorkspaceId=? AND ClusterId=? AND NodeName!='' AND ` + nodes + `
 AND MetricName IN (` + nativeNodeMetrics + `) AND bitAnd(Flags,1)=0
GROUP BY ClusterId,NodeName,MetricName
HAVING max(TimeUnix)>=?`
}

// addNative records a native metric's latest value. The node is as old as its oldest metric.
func (n *NodeCapacity) addNative(metric string, value float64, at time.Time, interval string) error {
	duration, err := time.ParseDuration(interval)
	if err != nil || duration <= 0 {
		return fmt.Errorf("invalid native node collection interval %q", interval)
	}
	if n.At.IsZero() || at.Before(n.At) {
		n.At = at
	}
	n.Stale = n.Stale || time.Since(at) > 3*duration
	switch metric {
	case "k8s.node.allocatable_cpu":
		n.CPU = new(int64(math.Round(value * 1000)))
	case "k8s.node.allocatable_memory":
		n.Memory = new(int64(value))
	case "k8s.node.condition_ready":
		switch value {
		case 0:
			n.Ready = new(false)
		case 1:
			n.Ready = new(true)
		}
	}
	return nil
}

const nativeNodeMetrics = "'k8s.node.allocatable_cpu','k8s.node.allocatable_memory','k8s.node.condition_ready'"

// CapacityNodePage is one page of a cluster's nodes, ranked by reservation.
type CapacityNodePage struct {
	Sample *CapacitySample
	Nodes  []NodeCapacity
	Total  int
}

// CapacityNodes searches, ranks and pages a cluster's nodes: every node with native
// capacity or reservations in the latest complete collection.
func (c *Client) CapacityNodes(
	ctx context.Context,
	cluster, search string,
	memory bool,
	limit, offset int,
) (CapacityNodePage, error) {
	ctx, cancel := c.queryContext(ctx)
	defer cancel()
	samples, err := c.capacitySamples(ctx, []string{cluster})
	if err != nil {
		return CapacityNodePage{}, err
	}
	page := CapacityNodePage{}
	if len(samples) > 0 {
		page.Sample = &samples[0]
	}
	reserved, args, err := capacityTotalsQuery(CapacityScope{Group: CapacityByNode})
	if err != nil {
		return CapacityNodePage{}, err
	}
	cohorts, err := capacityCohorts(ctx, samples)
	if err != nil {
		return CapacityNodePage{}, err
	}
	order := "r.runtime_cpu+r.build_cpu"
	if memory {
		order = "r.runtime_memory+r.build_memory"
	}
	// Native capacity and reservations are aggregated once per node. Row 1 always returns, so a page
	// past the end keeps the total.
	query := `SELECT node,node_cpu,node_memory,node_resources,total,position,metrics,latest,ats,intervals FROM (
 SELECT if(n.node!='',n.node,r.node) AS node,r.runtime_cpu+r.build_cpu AS node_cpu,
  r.runtime_memory+r.build_memory AS node_memory,r.resource_count AS node_resources,
  n.metrics AS metrics,n.latest AS latest,n.ats AS ats,n.intervals AS intervals,
  count() OVER () AS total,row_number() OVER (ORDER BY ` + order + ` DESC,node) AS position
 FROM (
  SELECT NodeName AS node,groupArray(MetricName) AS metrics,groupArray(Latest) AS latest,
   groupArray(At) AS ats,groupArray(Every) AS intervals
  FROM (` + nativeNodeQuery("true") + `) GROUP BY NodeName
 ) AS n FULL OUTER JOIN (` + reserved + `) AS r ON r.node=n.node
 WHERE positionCaseInsensitive(if(n.node!='',n.node,r.node),?)>0
) WHERE position=1 OR (position>? AND position<=?)
ORDER BY position`
	args = append(
		[]any{systemtenant.WorkspaceID, cluster, time.Now().Add(-CapacityLookback)},
		args...,
	)
	args = append(args, search, offset, offset+limit)
	rows, err := c.query(cohorts, "CapacityNodes", query, args...)
	if err != nil {
		return CapacityNodePage{}, fmt.Errorf("rank nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var node NodeCapacity
		var total, position uint64
		var metrics, intervals []string
		var latest []float64
		var ats []time.Time
		if err = rows.Scan(
			&node.Name,
			&node.RequestedCPU,
			&node.RequestedMemory,
			&node.Resources,
			&total,
			&position,
			&metrics,
			&latest,
			&ats,
			&intervals,
		); err != nil {
			return CapacityNodePage{}, err
		}
		page.Total = int(total)
		if int(position) <= offset {
			continue
		}
		node.Stale = len(metrics) == 0
		for i, metric := range metrics {
			if err = node.addNative(metric, latest[i], ats[i], intervals[i]); err != nil {
				return CapacityNodePage{}, err
			}
		}
		page.Nodes = append(page.Nodes, node)
	}
	return page, rows.Err()
}

// CapacitySamples returns the latest complete collection of each cluster. A cluster without
// one is absent, which coverage reports.
func (c *Client) CapacitySamples(ctx context.Context, clusters []string) ([]CapacitySample, error) {
	ctx, cancel := c.queryContext(ctx)
	defer cancel()
	return c.capacitySamples(ctx, clusters)
}

// CapacityInventory merges the reservations observed in samples.
func (c *Client) CapacityInventory(
	ctx context.Context,
	samples []CapacitySample,
	scope CapacityScope,
) ([]CapacityTotals, error) {
	ctx, cancel := c.queryContext(ctx)
	defer cancel()
	return c.capacityTotals(ctx, samples, scope)
}
