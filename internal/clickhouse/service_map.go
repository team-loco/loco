package clickhouse

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
)

const (
	// narrowestSlice is the shortest period a service map reads.
	narrowestSlice = time.Second
	// sliceTolerance is how much wider than the chosen slice one that does not fit may be. Each step
	// takes the square root of the ratio between them, so a week needs six.
	sliceTolerance = 1.25
	// resourceRows is two index blocks of otel_traces, what a resource can cost in one part.
	resourceRows = 2 * 8192
)

// serviceMapLimits bounds the rows one service map reads.
type serviceMapLimits struct {
	// budget is what a slice may read, unless its resources or the narrowest slice need more: every
	// resource and part costs at least one index block.
	budget uint64
	// perResource raises the budget to this many rows for each resource.
	perResource uint64
	// ceiling is the most any slice may read.
	ceiling uint64
	// backstop is where the server stops a read that outgrew its estimate.
	backstop uint64
}

var defaultServiceMapLimits = serviceMapLimits{
	budget: 500_000, perResource: resourceRows, ceiling: 2_000_000, backstop: 4_000_000,
}

// ServiceMapQuery selects the spans of one environment. Resources are the only ones a line can start
// or end at; a resource's name is its private hostname.
type ServiceMapQuery struct {
	WorkspaceID   string
	EnvironmentID string
	Resources     []ResourceName
	Start         time.Time
	End           time.Time
}

// QueryServiceMap reads which resources called each other in the newest part of the range that fits
// the row limits.
func (c *Client) QueryServiceMap(
	ctx context.Context,
	q ServiceMapQuery,
) (*observabilityv1.QueryServiceMapResponse, error) {
	return c.queryServiceMap(ctx, q, defaultServiceMapLimits)
}

func (c *Client) queryServiceMap(
	ctx context.Context,
	q ServiceMapQuery,
	limits serviceMapLimits,
) (*observabilityv1.QueryServiceMapResponse, error) {
	var lines []*observabilityv1.TrafficLine
	// A line joins two resources.
	if len(q.Resources) > 1 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, c.queryTimeout, errQueryTime)
		defer cancel()
		start, fits, err := c.serviceMapStart(ctx, q, limits)
		if err == nil && fits {
			q.Start = start
			lines, err = c.trafficLines(ctx, q, limits.backstop)
		}
		if err != nil && !overQueryLimit(ctx, err) {
			return nil, err
		}
		if err != nil || !fits {
			return &observabilityv1.QueryServiceMapResponse{TooMuchTraffic: true}, nil
		}
	}
	return &observabilityv1.QueryServiceMapResponse{
		Lines:         lines,
		ReadStartTime: timestamppb.New(q.Start),
		ReadEndTime:   timestamppb.New(q.End),
	}, nil
}

// serviceMapStart returns the start of the widest slice at the end of q's range that fits limits, and
// false when not even the narrowest does.
func (c *Client) serviceMapStart(
	ctx context.Context,
	q ServiceMapQuery,
	limits serviceMapLimits,
) (time.Time, bool, error) {
	wideRows, err := c.serviceMapRows(ctx, q)
	if err != nil {
		return time.Time{}, false, err
	}
	narrow, wide := narrowestSlice, q.End.Sub(q.Start)
	budget := min(max(limits.budget, limits.perResource*uint64(len(q.Resources))), limits.ceiling)
	if wideRows <= budget || wide <= narrow {
		return q.Start, wideRows <= limits.ceiling, nil
	}
	estimate := func(width time.Duration) (uint64, error) {
		slice := q
		slice.Start = q.End.Add(-width)
		return c.serviceMapRows(ctx, slice)
	}
	narrowRows, err := estimate(narrow)
	if err != nil || narrowRows > limits.ceiling {
		return time.Time{}, false, err
	}
	budget = min(max(budget, narrowRows*3/2), limits.ceiling)
	if wideRows <= budget {
		return q.Start, true, nil
	}
	for float64(wide) > float64(narrow)*sliceTolerance {
		width := time.Duration(math.Sqrt(float64(narrow) * float64(wide)))
		rows, err := estimate(width)
		if err != nil {
			return time.Time{}, false, err
		}
		if rows <= budget {
			narrow = width
		} else {
			wide = width
		}
	}
	return q.End.Add(-narrow), true, nil
}

// serviceMapRows is how many rows ClickHouse expects a read of q to scan.
func (c *Client) serviceMapRows(ctx context.Context, q ServiceMapQuery) (uint64, error) {
	b := newNamedBinder()
	query := "EXPLAIN ESTIMATE SELECT TraceId FROM otel_traces WHERE " + q.where(b)
	result, err := c.query(b.context(ctx), "EstimateServiceMap", query)
	if err != nil {
		return 0, fmt.Errorf("estimate service map: %w", err)
	}
	defer result.Close()
	var total uint64
	for result.Next() {
		var database, table string
		var parts, rows, marks uint64
		if err = result.Scan(&database, &table, &parts, &rows, &marks); err != nil {
			return 0, fmt.Errorf("scan service map estimate: %w", err)
		}
		total += rows
	}
	if err = result.Err(); err != nil {
		return 0, fmt.Errorf("read service map estimate: %w", err)
	}
	return total, nil
}

func (q ServiceMapQuery) where(b namedBinder) string {
	scope := tenancyScope{workspaceID: q.WorkspaceID, environmentID: q.EnvironmentID, resourceIDs: q.ids()}
	return scope.where(b) +
		" AND Timestamp >= fromUnixTimestamp64Nano(" + b.num(q.Start.UnixNano()) + ")" +
		" AND Timestamp <= fromUnixTimestamp64Nano(" + b.num(q.End.UnixNano()) + ")"
}

func (q ServiceMapQuery) ids() []string {
	ids := make([]string, len(q.Resources))
	for i, resource := range q.Resources {
		ids[i] = resource.ID
	}
	return ids
}

func (c *Client) trafficLines(
	ctx context.Context,
	q ServiceMapQuery,
	maxRows uint64,
) ([]*observabilityv1.TrafficLine, error) {
	query, b := trafficLinesQuery(q, maxRows, c.queryTimeout)
	rows, err := c.query(b.context(ctx), "QueryServiceMap", query)
	if err != nil {
		return nil, fmt.Errorf("query service map: %w", err)
	}
	defer rows.Close()
	var lines []*observabilityv1.TrafficLine
	for rows.Next() {
		line := &observabilityv1.TrafficLine{}
		if err = rows.Scan(&line.CallerResourceId, &line.CalleeResourceId, &line.MostlyFailed); err != nil {
			return nil, fmt.Errorf("scan traffic line: %w", err)
		}
		lines = append(lines, line)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("read service map: %w", err)
	}
	return lines, nil
}

// calledHost is the host a client span names, without its port. The worker's collector renames
// http.url to url.full. domain() is empty for a host without a dot, which a private hostname is.
const calledHost = `splitByChar(':', multiIf(
 SpanAttributes['server.address'] != '', SpanAttributes['server.address'],
 SpanAttributes['net.peer.name'] != '', SpanAttributes['net.peer.name'],
 SpanAttributes['peer.service'] != '', SpanAttributes['peer.service'],
 extract(SpanAttributes['url.full'], '://(?:[^/?#]*@)?([^/:?#]+)')))[1]`

// trafficLinesQuery joins calls in one scan by grouping on the calling span: every span is a row under
// its own ID as a possible caller, and a server span is also a row under its parent's ID as the callee.
// A client span is one call to each callee; under any other span, each server span is a call.
// Resources are their positions in ids, 0 for none. A private hostname is the resource's name, alone or
// followed by its namespace, which ends with the environment's ID.
func trafficLinesQuery(q ServiceMapQuery, maxRows uint64, timeout time.Duration) (string, namedBinder) {
	b := newNamedBinder()
	names := make([]string, len(q.Resources))
	for i, resource := range q.Resources {
		names[i] = resource.Name
	}
	query := `WITH ` + b.strs(q.ids()) + ` AS ids, ` + b.strs(names) + ` AS names
SELECT ids[caller], ids[line.1], countIf(line.2) * 2 > count()
FROM (
 SELECT max(own) AS caller, max(calls) AS client, max(calls AND failed) AS call_failed,
  groupArrayIf((server, failed), server != 0) AS served,
  arrayDistinct(arrayPushBack(served.1, max(named))) AS callees,
  if(client, arrayMap(c -> (c, call_failed OR has(served, (c, true))), callees), served) AS lines
 FROM (
  SELECT toUInt16(indexOf(ids, ResourceId)) AS self, StatusCode = 'Error' AS failed,
   SpanKind IN ('Client', 'Producer') AS calls,
   if(calls, splitByChar('.', ` + calledHost + `), []) AS host,
   length(host) = 1 OR endsWith(host[2], ` + b.str(q.EnvironmentID) + `) AS private,
   if(private, toUInt16(indexOf(names, host[1])), 0) AS named,
   arrayJoin(if(SpanKind IN ('Server', 'Consumer') AND ParentSpanId != '',
    [(SpanId, self, 0), (ParentSpanId, 0, self)], [(SpanId, self, 0)])) AS side,
   cityHash64(TraceId, side.1) AS call, side.2 AS own, side.3 AS server
  FROM otel_traces WHERE ` + q.where(b) + `
 ) GROUP BY call HAVING caller != 0
) ARRAY JOIN lines AS line
WHERE line.1 NOT IN (0, caller)
GROUP BY caller, line.1 ORDER BY caller, line.1
SETTINGS max_execution_time = ` + strconv.Itoa(int(timeout.Seconds())) + `,
 max_rows_to_read = ` + strconv.FormatUint(maxRows, 10)
	return query, b
}
