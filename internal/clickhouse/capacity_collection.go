package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/team-loco/loco/internal/capacitymetrics"
	"github.com/team-loco/loco/internal/systemtenant"
)

var ErrCapacitySampleUnavailable = errors.New("capacity collection is unavailable")
var ErrCapacitySampleID = errors.New("invalid capacity sample ID")

// CapacitySampleAt resolves a pinned collection ID and confirms the collection is still complete.
func (c *Client) CapacitySampleAt(ctx context.Context, cluster, id string) (CapacitySample, error) {
	ctx, cancel := c.queryContext(ctx)
	defer cancel()
	separator := strings.LastIndexByte(id, ':')
	if separator <= 0 {
		return CapacitySample{}, ErrCapacitySampleID
	}
	millis, err := strconv.ParseInt(id[separator+1:], 10, 64)
	if err != nil {
		return CapacitySample{}, ErrCapacitySampleID
	}
	sample := CapacitySample{Cluster: cluster, Source: id[:separator], At: time.UnixMilli(millis)}
	if sample.At.Before(time.Now().Add(-CapacityLookback)) {
		return CapacitySample{}, ErrCapacitySampleUnavailable
	}
	var count uint64
	var expected float64
	var interval string
	err = c.scanRow(
		ctx,
		"CapacitySampleAt",
		`SELECT count(),max(Value),any(ResourceAttributes['loco.collection.interval'])
FROM otel_metrics_gauge WHERE WorkspaceId=? AND ClusterId=?
AND MetricName=? AND Attributes['source_id']=? AND TimeUnix=fromUnixTimestamp64Milli(?) AND bitAnd(Flags,1)=0`,
		[]any{systemtenant.WorkspaceID, cluster, capacitymetrics.Pods, sample.Source, millis},
		&count, &expected, &interval,
	)
	if err != nil {
		return CapacitySample{}, err
	}
	if count == 0 {
		return CapacitySample{}, ErrCapacitySampleUnavailable
	}
	duration, err := time.ParseDuration(interval)
	if err != nil || duration <= 0 {
		return CapacitySample{}, fmt.Errorf("invalid capacity collection interval %q", interval)
	}
	sample.Interval = duration
	membership, err := c.capacityMembership(ctx, []CapacitySample{sample})
	if err != nil {
		return CapacitySample{}, err
	}
	members := membership[cluster+":"+sample.ID()]
	complete := float64(members.cpu) == expected && float64(members.memory) == expected &&
		float64(members.pods) == expected
	if !complete {
		return CapacitySample{}, ErrCapacitySampleUnavailable
	}
	return sample, nil
}

// CapacityNodeNative reads one node's native capacity; ok is false when it reports none.
func (c *Client) CapacityNodeNative(ctx context.Context, cluster, name string) (NodeCapacity, bool, error) {
	ctx, cancel := c.queryContext(ctx)
	defer cancel()
	native, err := c.nodeCapacities(ctx, cluster, []string{name})
	if err != nil {
		return NodeCapacity{}, false, err
	}
	if node, ok := native[name]; ok {
		return node, true, nil
	}
	return NodeCapacity{Name: name, Stale: true}, false, nil
}

// CapacityConsumerQuery selects one page of a node's namespaces, or of one workspace's resources.
type CapacityConsumerQuery struct {
	Node, Workspace, Namespace string
	Sort                       string
	NameIDs, Names             []string
	Ascending                  bool
	Memory                     bool
	RemainderOnly              bool
	// Search keeps consumers whose ID contains it or whose ID is in Matches.
	Search        string
	Matches       []string
	Limit, Offset int
}

// CapacityConsumerPage ranks consumers by the selected metric. Top holds the largest
// TopConsumers; Remainder sums the rest. A consumer's Resource holds its namespace, or in a
// workspace its resource, empty for pods without one.
type CapacityConsumerPage struct {
	Top              []CapacityTotals
	Remainder        *CapacityTotals
	RemainderMembers int
	Consumers        []CapacityTotals
	Total            int
	// Every reservation on the node.
	NodeCPU, NodeMemory int64
	NodeResources       int32
}

const TopConsumers = 12

// CapacityConsumers ranks, groups, searches, counts and pages a node's consumers in
// one query over a pinned collection.
func (c *Client) CapacityConsumers(
	ctx context.Context,
	sample CapacitySample,
	q CapacityConsumerQuery,
) (CapacityConsumerPage, error) {
	ctx, cancel := c.queryContext(ctx)
	defer cancel()
	// Resources aggregate across the whole node, so the node's totals stay whole-node;
	// the selected workspace scopes only the consumers.
	scope := CapacityScope{Group: CapacityByNamespace, Node: q.Node}
	if q.Workspace != "" {
		scope.Group = CapacityByResource
	}
	if q.Namespace != "" {
		scope.Group = CapacityByPod
	}
	totals, totalArgs, err := capacityTotalsQuery(scope)
	if err != nil {
		return CapacityConsumerPage{}, err
	}
	cohorts, err := capacityCohorts(ctx, []CapacitySample{sample})
	if err != nil {
		return CapacityConsumerPage{}, err
	}
	metric := PodCPU
	if q.Memory {
		metric = PodMemory
	}
	order := metric + " DESC,id"
	var nameArgs []any
	if q.Sort != "" {
		column := map[string]string{
			"name": "id", PodCPU: PodCPU, PodMemory: PodMemory, "pods": "pods", "resources": "resources",
		}[q.Sort]
		if column == "" {
			return CapacityConsumerPage{}, errors.New("invalid consumer sort")
		}
		if q.Sort == "name" && len(q.NameIDs) > 0 {
			column = "transform(id,?,?,id)"
			nameArgs = []any{q.NameIDs, q.Names}
		}
		order = column + " DESC,id"
		if q.Ascending {
			order = column + " ASC,id"
		}
	}
	// One aggregation ranks every consumer. Window totals carry the remainder, the match
	// count and the node's totals on every returned row, so an empty page keeps them.
	// Namespaces without a workspace count no resources.
	query := `SELECT id,organization,workspace,cpu,memory,pods,resources,top,
 hit AND matched_position BETWEEN ? AND ? AS on_page,matched,
 rest_cpu,rest_memory,rest_pods,rest_resources,rest_members,node_cpu,node_memory,node_resources
FROM (
 SELECT *,
  listed AND (NOT ? OR has(?,id) OR positionCaseInsensitive(id,?)>0) AS hit,
  toInt64(countIf(hit) OVER ()) AS matched,
  toInt64(countIf(hit) OVER (ORDER BY consumer DESC,` + order + ` ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW))
   AS matched_position,
  sumIf(cpu,remainder) OVER () AS rest_cpu,sumIf(memory,remainder) OVER () AS rest_memory,
  sumIf(pods,remainder) OVER () AS rest_pods,sumIf(resources,remainder) OVER () AS rest_resources,
  toInt64(countIf(remainder) OVER ()) AS rest_members,
  sum(cpu) OVER () AS node_cpu,sum(memory) OVER () AS node_memory,sum(resources) OVER () AS node_resources
 FROM (
  SELECT *,consumer AND (NOT ? OR rank>?) AS listed,consumer AND rank>? AS remainder,consumer AND rank<=? AS top
  FROM (
   SELECT resource AS id,organization,workspace,runtime_cpu+build_cpu AS cpu,
    runtime_memory+build_memory AS memory,toInt64(pod_count) AS pods,
    toInt64(if(workspace='',0,resource_count)) AS resources,
    (?='' OR workspace=?) AND (?='' OR startsWith(resource,concat(?,'/'))) AS consumer,
    row_number() OVER (PARTITION BY consumer ORDER BY ` + metric + ` DESC,id) AS rank
   FROM (` + totals + `)
  )
 )
)
WHERE top OR on_page
ORDER BY consumer DESC,matched_position`
	matches := q.Matches
	if matches == nil {
		matches = []string{}
	}
	// Placeholders in the order they appear in the query text.
	args := append([]any{q.Offset + 1, q.Offset + q.Limit, q.Search != "", matches, q.Search}, nameArgs...)
	args = append(args, []any{
		q.RemainderOnly, TopConsumers, TopConsumers, TopConsumers,
		q.Workspace, q.Workspace, q.Namespace, q.Namespace,
	}...)
	args = append(args, totalArgs...)
	rows, err := c.query(cohorts, "CapacityConsumers", query, args...)
	if err != nil {
		return CapacityConsumerPage{}, fmt.Errorf("rank node consumers: %w", err)
	}
	defer rows.Close()
	page := CapacityConsumerPage{}
	for rows.Next() {
		var row, rest CapacityTotals
		var pods, resources, restPods, restResources, restMembers, matched, nodeResources int64
		var top, onPage bool
		if err = rows.Scan(&row.Resource, &row.Organization, &row.Workspace, &row.CPU, &row.Memory, &pods,
			&resources, &top, &onPage, &matched, &rest.CPU, &rest.Memory, &restPods, &restResources, &restMembers,
			&page.NodeCPU, &page.NodeMemory, &nodeResources); err != nil {
			return CapacityConsumerPage{}, err
		}
		row.Pods, row.Resources = int32(pods), int32(resources)
		rest.Pods, rest.Resources = int32(restPods), int32(restResources)
		page.Total, page.NodeResources = int(matched), int32(nodeResources)
		if restMembers > 0 {
			page.Remainder, page.RemainderMembers = &rest, int(restMembers)
		}
		if top {
			page.Top = append(page.Top, row)
		}
		if onPage {
			page.Consumers = append(page.Consumers, row)
		}
	}
	return page, rows.Err()
}

// CapacityClusterNative sums each node's most recent native allocatable capacity.
func (c *Client) CapacityClusterNative(ctx context.Context, sample CapacitySample) (NodeCapacity, bool, error) {
	nodes, err := c.nodeCapacities(ctx, sample.Cluster, nil)
	if err != nil {
		return NodeCapacity{}, false, err
	}
	if len(nodes) == 0 {
		return NodeCapacity{Stale: true}, false, nil
	}
	// A native collector can miss a node that the complete reservation sample still contains.
	// Such a partial denominator must not be presented as the cluster's capacity.
	reserved, err := c.CapacityTotals(ctx, sample, CapacityScope{Group: CapacityByNode})
	if err != nil {
		return NodeCapacity{}, false, err
	}
	for _, row := range reserved {
		if _, ok := nodes[row.Node]; !ok {
			nodes[row.Node] = NodeCapacity{Name: row.Node, Stale: true}
		}
	}
	var cpu, memory int64
	out := NodeCapacity{CPU: &cpu, Memory: &memory}
	for _, node := range nodes {
		if node.CPU == nil {
			out.CPU = nil
		} else {
			cpu += *node.CPU
		}
		if node.Memory == nil {
			out.Memory = nil
		} else {
			memory += *node.Memory
		}
		out.Stale = out.Stale || node.Stale
		if node.CPU == nil || node.Memory == nil {
			out.Stale = true
		}
		if node.At.IsZero() {
			continue
		}
		if out.At.IsZero() || node.At.Before(out.At) {
			out.At = node.At
		}
	}
	return out, true, nil
}
