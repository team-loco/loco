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
var ErrCapacityNodeUnavailable = errors.New("node is not in the capacity collection")

// CapacitySampleAt resolves a pinned collection ID and confirms the collection is still complete.
func (c *Client) CapacitySampleAt(ctx context.Context, cluster, id string) (CapacitySample, error) {
	ctx, cancel := context.WithTimeout(ctx, c.queryTimeout)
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
	err = c.conn.QueryRow(
		ctx,
		`SELECT count(),max(Value),any(ResourceAttributes['loco.collection.interval'])
FROM otel_metrics_gauge WHERE WorkspaceId=? AND ClusterId=?
AND MetricName=? AND Attributes['source_id']=? AND TimeUnix=fromUnixTimestamp64Milli(?) AND bitAnd(Flags,1)=0`,
		systemtenant.WorkspaceID,
		cluster,
		capacitymetrics.Pods,
		sample.Source,
		millis,
	).Scan(&count, &expected, &interval)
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

// CapacityNode reads one node's native capacity and its reservations in a pinned collection.
func (c *Client) CapacityNode(ctx context.Context, sample CapacitySample, name string) (NodeCapacity, error) {
	ctx, cancel := context.WithTimeout(ctx, c.queryTimeout)
	defer cancel()
	native, err := c.nodeCapacities(ctx, []string{sample.Cluster}, []string{name})
	if err != nil {
		return NodeCapacity{}, err
	}
	totals, err := c.capacityTotals(ctx, []CapacitySample{sample}, CapacityScope{Group: CapacityByNode, Node: name})
	if err != nil {
		return NodeCapacity{}, err
	}
	node := NodeCapacity{Name: name, Stale: true}
	found := false
	for _, row := range native[sample.Cluster] {
		node, found = row, true
	}
	for _, row := range totals {
		found = true
		node.RequestedCPU = row.CPU + row.BuildCPU
		node.RequestedMemory = row.Memory + row.BuildMemory
		node.Resources = row.Resources
	}
	if !found {
		return NodeCapacity{}, ErrCapacityNodeUnavailable
	}
	return node, nil
}

// CapacityConsumerQuery selects one page of a node's workspaces, or of one workspace's resources.
type CapacityConsumerQuery struct {
	Node, Workspace string
	Memory          bool
	RemainderOnly   bool
	// Search keeps consumers whose ID contains it or whose ID is in Matches.
	Search        string
	Matches       []string
	Limit, Offset int
}

// CapacityConsumerPage ranks consumers by the selected metric. Top holds the largest
// TopConsumers; Remainder sums the rest; System holds pods outside any consumer.
type CapacityConsumerPage struct {
	Top               []CapacityTotals
	Remainder, System *CapacityTotals
	RemainderMembers  int
	Consumers         []CapacityTotals
	Total             int
}

const TopConsumers = 12

// CapacityConsumers ranks, groups, searches, counts and pages a node's consumers in
// one query over a pinned collection.
func (c *Client) CapacityConsumers(
	ctx context.Context,
	sample CapacitySample,
	q CapacityConsumerQuery,
) (CapacityConsumerPage, error) {
	ctx, cancel := context.WithTimeout(ctx, c.queryTimeout)
	defer cancel()
	scope := CapacityScope{Group: CapacityByWorkspace, Node: q.Node}
	key := "workspace"
	if q.Workspace != "" {
		scope = CapacityScope{Group: CapacityByResource, Node: q.Node, Workspace: q.Workspace}
		key = ResourceField
	}
	totals, args, err := capacityTotalsQuery(scope)
	if err != nil {
		return CapacityConsumerPage{}, err
	}
	cohorts, err := capacityCohorts(ctx, []CapacitySample{sample})
	if err != nil {
		return CapacityConsumerPage{}, err
	}
	metric := "cpu"
	if q.Memory {
		metric = "memory"
	}
	searching := q.Search != ""
	query := `WITH ranked AS (
 SELECT ` + key + ` AS id,organization,workspace,runtime_cpu+build_cpu AS cpu,
  runtime_memory+build_memory AS memory,toInt64(pod_count) AS pods,toInt64(resource_count) AS resources,
  row_number() OVER (PARTITION BY id='' ORDER BY ` + metric + ` DESC,id) AS rank
 FROM (` + totals + `)
)
SELECT part,consumer,org,ws,cpu_total,memory_total,pod_total,resource_total,members,ordinal FROM (
 SELECT multiIf(id='','system',rank<=?,'top','other') AS part,if(part='top',id,'') AS consumer,
  any(organization) AS org,any(workspace) AS ws,sum(cpu) AS cpu_total,sum(memory) AS memory_total,
  sum(pods) AS pod_total,sum(resources) AS resource_total,toInt64(count()) AS members,min(rank) AS ordinal
 FROM ranked GROUP BY part,consumer
 UNION ALL
 SELECT 'page',id,organization,workspace,cpu,memory,pods,resources,matched,position FROM (
  SELECT *,toInt64(count() OVER ()) AS matched,row_number() OVER (ORDER BY rank) AS position FROM ranked
  WHERE id!='' AND (NOT ? OR rank>?) AND (NOT ? OR has(?,id) OR positionCaseInsensitive(id,?)>0)
 ) WHERE position=1 OR (position>? AND position<=?)
) ORDER BY part,ordinal`
	matches := q.Matches
	if matches == nil {
		matches = []string{}
	}
	args = append(
		args,
		TopConsumers,
		q.RemainderOnly,
		TopConsumers,
		searching,
		matches,
		q.Search,
		q.Offset,
		q.Offset+q.Limit,
	)
	rows, err := c.conn.Query(cohorts, query, args...)
	if err != nil {
		return CapacityConsumerPage{}, fmt.Errorf("rank node consumers: %w", err)
	}
	defer rows.Close()
	page := CapacityConsumerPage{}
	for rows.Next() {
		var part, id string
		var row CapacityTotals
		var pods, resources, members int64
		var position uint64
		if err = rows.Scan(&part, &id, &row.Organization, &row.Workspace, &row.CPU, &row.Memory,
			&pods, &resources, &members, &position); err != nil {
			return CapacityConsumerPage{}, err
		}
		row.Pods, row.Resources = int32(pods), int32(resources)
		if key == "resource" {
			row.Resource = id
		} else {
			row.Workspace = id
		}
		switch part {
		case "top":
			page.Top = append(page.Top, row)
		case "other":
			page.Remainder, page.RemainderMembers = new(row), int(members)
		case "system":
			page.System = new(row)
		case "page":
			page.Total = int(members)
			if int(position) > q.Offset {
				page.Consumers = append(page.Consumers, row)
			}
		}
	}
	return page, rows.Err()
}
