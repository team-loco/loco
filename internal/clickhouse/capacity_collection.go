package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	chdriver "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/ext"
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
	collections, err := c.capacityCollections(
		ctx,
		"CapacitySampleAt",
		capacityCollectionQuery("Cluster=? AND TimeUnix=fromUnixTimestamp64Milli(?) AND Source=?"),
		cluster, millis, sample.Source,
	)
	if err != nil {
		return CapacitySample{}, err
	}
	if len(collections) == 0 || !collections[0].complete() {
		return CapacitySample{}, ErrCapacitySampleUnavailable
	}
	return collections[0].CapacitySample, nil
}

// CapacityNodeNative reads one node's native capacity; ok is false when it reports none.
func (c *Client) CapacityNodeNative(ctx context.Context, cluster, name string) (NodeCapacity, bool, error) {
	ctx, cancel := c.queryContext(ctx)
	defer cancel()
	native, err := c.nodeCapacities(ctx, cluster, name)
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
	// WorkspaceNames and EnvironmentNames map IDs to names and travel as external tables. A
	// namespace sorts by its workspace's name, then its environment's name, then its ID, and a
	// search also matches those names. A namespace without a workspace uses its own ID.
	WorkspaceNames, EnvironmentNames map[string]string
	// Search keeps consumers whose ID contains it, whose ID is in Matches, or whose workspace or
	// environment name contains it.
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
	matchClause := ""
	if len(q.Matches) > 0 {
		matchClause = " OR id IN (SELECT Id FROM capacity_resource_matches)"
		if cohorts, err = withCapacityIDs(cohorts, "capacity_resource_matches", q.Matches, nil); err != nil {
			return CapacityConsumerPage{}, err
		}
	}
	sortsByName := q.Sort == "name"
	byName := q.Workspace == "" && q.Namespace == "" && (q.Search != "" || sortsByName)
	var names ownerNames
	if byName {
		if cohorts, names, err = attachOwnerNames(cohorts, q); err != nil {
			return CapacityConsumerPage{}, err
		}
	}
	metric := PodCPU
	if q.Memory {
		metric = PodMemory
	}
	order := metric + " DESC,id"
	nameKeys := false
	if q.Sort != "" {
		column := map[string]string{
			"name": "id", PodCPU: PodCPU, PodMemory: PodMemory, "pods": "pods", "resources": "resources",
		}[q.Sort]
		if column == "" {
			return CapacityConsumerPage{}, errors.New("invalid consumer sort")
		}
		switch {
		case sortsByName && len(q.NameIDs) > 0:
			column = "transform(id," + orderedIDs("capacity_resource_names") + "," +
				orderedNames("capacity_resource_names") + ",id)"
			if cohorts, err = withCapacityIDs(cohorts, "capacity_resource_names", q.NameIDs, q.Names); err != nil {
				return CapacityConsumerPage{}, err
			}
		case sortsByName && byName:
			nameKeys = true
		}
		direction := "DESC"
		if q.Ascending {
			direction = "ASC"
		}
		order = column + " " + direction
		if nameKeys {
			workspaceKey := "if(workspace_name='',id,workspace_name)"
			order = "lowerUTF8(" + workspaceKey + ") " + direction + "," + workspaceKey + " " + direction +
				",lowerUTF8(environment_name) " + direction + ",environment_name " + direction
		}
		order += ",id"
	}
	// One aggregation ranks every consumer. Window totals carry the remainder, the match
	// count and the node's totals on every returned row, so an empty page keeps them.
	// Namespaces without a workspace count no resources.
	query := `SELECT id,organization,workspace,environment_id,cpu,memory,pods,resources,top,
 hit AND matched_position BETWEEN ? AND ? AS on_page,matched,
 rest_cpu,rest_memory,rest_pods,rest_resources,rest_members,node_cpu,node_memory,node_resources
FROM (
 SELECT *,
  listed AND (NOT ? OR positionCaseInsensitive(id,?)>0` + matchClause + names.search + `) AS hit,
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
   SELECT resource AS id,organization,workspace,environment_id,runtime_cpu+build_cpu AS cpu,
    runtime_memory+build_memory AS memory,toInt64(pod_count) AS pods,
    toInt64(if(workspace='',0,resource_count)) AS resources,
    (?='' OR workspace=?) AND (?='' OR startsWith(resource,concat(?,'/'))) AS consumer,
    row_number() OVER (PARTITION BY consumer ORDER BY ` + metric + ` DESC,id) AS rank` + names.columns + `
   FROM (` + totals + `)
  )
 )
)
WHERE top OR on_page
ORDER BY consumer DESC,matched_position`
	// Placeholders in the order they appear in the query text.
	args := []any{q.Offset + 1, q.Offset + q.Limit, q.Search != "", q.Search}
	for range names.searchArgs {
		args = append(args, q.Search)
	}
	args = append(args,
		q.RemainderOnly, TopConsumers, TopConsumers, TopConsumers,
		q.Workspace, q.Workspace, q.Namespace, q.Namespace,
	)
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
		if err = rows.Scan(
			&row.Resource,
			&row.Organization,
			&row.Workspace,
			&row.Environment,
			&row.CPU,
			&row.Memory,
			&pods,
			&resources,
			&top,
			&onPage,
			&matched,
			&rest.CPU,
			&rest.Memory,
			&restPods,
			&restResources,
			&restMembers,
			&page.NodeCPU,
			&page.NodeMemory,
			&nodeResources,
		); err != nil {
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
	nodes, err := c.nodeCapacities(ctx, sample.Cluster, "")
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

// ownerNames is the SQL that adds a namespace's workspace and environment names to its row and
// matches a search against them.
type ownerNames struct {
	columns, search string
	searchArgs      int
}

// attachOwnerNames attaches the workspace and environment names as external tables.
func attachOwnerNames(ctx context.Context, q CapacityConsumerQuery) (context.Context, ownerNames, error) {
	workspaceIDs, workspaceNames := mapEntries(q.WorkspaceNames)
	environmentIDs, environmentNames := mapEntries(q.EnvironmentNames)
	ctx, err := withCapacityIDs(ctx, "capacity_workspaces", workspaceIDs, workspaceNames)
	if err != nil {
		return nil, ownerNames{}, err
	}
	ctx, err = withCapacityIDs(ctx, "capacity_environments", environmentIDs, environmentNames)
	if err != nil {
		return nil, ownerNames{}, err
	}
	names := ownerNames{columns: `,
    transform(workspace,` + orderedIDs("capacity_workspaces") + `,
     ` + orderedNames("capacity_workspaces") + `,'') AS workspace_name,
    transform(environment_id,` + orderedIDs("capacity_environments") + `,
     ` + orderedNames("capacity_environments") + `,'') AS environment_name`}
	if q.Search == "" {
		return ctx, names, nil
	}
	names.search = `
   OR positionCaseInsensitiveUTF8(workspace_name,?)>0 OR positionCaseInsensitiveUTF8(environment_name,?)>0`
	names.searchArgs = 2
	// The combined label matches only a search that contains its separator.
	if strings.Contains(q.Search, "/") {
		names.search += `
   OR positionCaseInsensitiveUTF8(if(workspace_name='','',if(environment_name='',workspace_name,
    concat(workspace_name,' / ',environment_name))),?)>0`
		names.searchArgs = 3
	}
	return ctx, names, nil
}

// orderedIDs and orderedNames read a table of IDs and names as two arrays in ID order, so the
// i-th name belongs to the i-th ID.
func orderedIDs(table string) string {
	return "(SELECT groupArray(Id) FROM (SELECT Id FROM " + table + " ORDER BY Id))"
}

func orderedNames(table string) string {
	return "(SELECT groupArray(Name) FROM (SELECT Id,Name FROM " + table + " ORDER BY Id))"
}

// mapEntries lists a map's keys and values in matching order.
func mapEntries(entries map[string]string) (keys, values []string) {
	keys, values = make([]string, 0, len(entries)), make([]string, 0, len(entries))
	for key, value := range entries {
		keys, values = append(keys, key), append(values, value)
	}
	return keys, values
}

// withCapacityIDs attaches IDs, with a name for each when names is not nil, as an external table.
func withCapacityIDs(ctx context.Context, name string, ids, names []string) (context.Context, error) {
	columns := []func(*ext.Table) error{ext.Column("Id", capacityStringType)}
	if names != nil {
		columns = append(columns, ext.Column("Name", capacityStringType))
	}
	table, err := ext.NewTable(name, columns...)
	if err != nil {
		return nil, err
	}
	for i, id := range ids {
		row := []any{id}
		if names != nil {
			row = append(row, names[i])
		}
		if err = table.Append(row...); err != nil {
			return nil, err
		}
	}
	return chdriver.Context(ctx, chdriver.WithExternalTable(table)), nil
}
