package clickhouse

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/collector/pdata/ptrace"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
)

func traceScope(scope *observabilityv1.Scope, b binder) []string {
	where := []string{workspaceColumn + " = " + b.str(scope.GetWorkspaceId())}
	if len(scope.GetResourceIds()) > 0 {
		where = append(where, columnIn(resourceColumn, scope.GetResourceIds(), b))
	}
	if scope.GetEnvironmentId() != "" {
		where = append(where, environmentColumn+" = "+b.str(scope.GetEnvironmentId()))
	}
	return where
}

// GetTrace runs its queries at once, and the spans alone decide whether any are left out.
func (c *Client) GetTrace(
	ctx context.Context,
	req *observabilityv1.GetTraceRequest,
) (*observabilityv1.GetTraceResponse, error) {
	response := &observabilityv1.GetTraceResponse{}
	var spans []*observabilityv1.TraceSpan
	var spanBytes []uint64
	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() (err error) {
		spans, spanBytes, err = c.traceSpans(groupCtx, req)
		return err
	})
	group.Go(func() error { return c.traceTotals(groupCtx, req, response) })
	group.Go(func() (err error) {
		response.LinkedFrom, response.LinkedFromTruncated, err = c.linkedFrom(groupCtx, req)
		return err
	})
	group.Go(func() (err error) {
		response.LinkedTo, response.LinkedToTruncated, err = c.linkedTo(groupCtx, req)
		return err
	})
	if err := group.Wait(); err != nil {
		return nil, err
	}
	kept := keptSpanCount(spans, spanBytes)
	response.Spans = spans[:kept]
	response.SpansTruncated = kept < len(spans)
	response.SpanCount = spanCount(kept, response.GetSpansTruncated(), response.GetSpanCount())
	if linked := fitting(response.GetLinkedFrom(), maxLinkedBytes); linked < len(response.GetLinkedFrom()) {
		response.LinkedFrom, response.LinkedFromTruncated = response.GetLinkedFrom()[:linked], true
	}
	if linked := fitting(response.GetLinkedTo(), maxLinkedBytes); linked < len(response.GetLinkedTo()) {
		response.LinkedTo, response.LinkedToTruncated = response.GetLinkedTo()[:linked], true
	}
	return response, nil
}

// These caps, which the proto documents, keep a GetTraceResponse under the 4 MiB an RPC client reads.
const (
	maxTraceSpans  = 5000
	maxSpansBytes  = 3 << 20
	maxSpanBytes   = 1 << 20
	maxLinkedBytes = 256 << 10
	// maxReadBytes caps the spans ClickHouse sends the API by SpanBytes, which overcounts small attributes most.
	maxReadBytes = 2 * maxSpansBytes
)

// fitting is how many leading messages encode to at most limit bytes in a repeated field numbered below 16.
func fitting[M proto.Message](messages []M, limit int) int {
	for i, message := range messages {
		if limit -= 1 + protowire.SizeBytes(proto.Size(message)); limit < 0 {
			return i
		}
	}
	return len(messages)
}

// keptSpanCount is how many leading spans stay within maxTraceSpans, maxReadBytes and maxSpansBytes.
func keptSpanCount(spans []*observabilityv1.TraceSpan, spanBytes []uint64) int {
	kept, read := 0, uint64(0)
	for kept < min(len(spans), maxTraceSpans) {
		if read += min(spanBytes[kept], maxSpanBytes); read > maxReadBytes {
			break
		}
		kept++
	}
	return fitting(spans[:kept], maxSpansBytes)
}

// spanCount corrects total, which is read beside the spans and can miss or add one stored between the reads.
func spanCount(kept int, truncated bool, total uint64) uint64 {
	if truncated {
		return max(total, uint64(kept)+1)
	}
	return uint64(kept)
}

// traceTotals sets the span count, error count and duration of the whole trace.
func (c *Client) traceTotals(
	ctx context.Context,
	req *observabilityv1.GetTraceRequest,
	response *observabilityv1.GetTraceResponse,
) error {
	query, args := buildTraceTotalsQuery(req, c.queryTimeout)
	if err := c.scanRow(ctx, "GetTraceTotals", query, args,
		&response.SpanCount, &response.ErrorCount, &response.DurationNanos,
	); err != nil {
		return fmt.Errorf("clickhouse trace totals query: %w", err)
	}
	return nil
}

func buildTraceTotalsQuery(req *observabilityv1.GetTraceRequest, timeout time.Duration) (string, []any) {
	b := &positionalBinder{}
	query := traceBounds(req, b) + " SELECT uniqExact(SpanId), uniqExactIf(SpanId, StatusCode = " +
		b.str(ptrace.StatusCodeError.String()) + "), " + traceDurationSQL + " " + traceRows(req, b) +
		fmt.Sprintf(" SETTINGS max_execution_time = %d", int(timeout.Seconds()))
	return query, b.args
}

// traceSpans returns the first spans of the trace, one per span ID, and the SpanBytes of each.
func (c *Client) traceSpans(
	ctx context.Context,
	req *observabilityv1.GetTraceRequest,
) ([]*observabilityv1.TraceSpan, []uint64, error) {
	query, args := buildGetTraceQuery(req, c.queryTimeout)
	rows, err := c.query(ctx, "GetTrace", query, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("clickhouse trace query: %w", err)
	}
	defer rows.Close()
	var spans []*observabilityv1.TraceSpan
	var spanBytes []uint64
	for rows.Next() {
		span := &observabilityv1.TraceSpan{}
		var size uint64
		var timestamp time.Time
		var eventTimes []time.Time
		var eventNames []string
		var eventAttributes []map[string]string
		var linkTraceIDs, linkSpanIDs []string
		var linkAttributes []map[string]string
		if err = rows.Scan(
			&timestamp,
			&span.TraceId,
			&span.SpanId,
			&span.ParentSpanId,
			&span.Name,
			&span.Kind,
			&span.ServiceName,
			&span.DurationNanos,
			&span.StatusCode,
			&span.StatusMessage,
			&span.WorkspaceId,
			&span.EnvironmentId,
			&span.ResourceId,
			&span.ResourceAttributes,
			&span.SpanAttributes,
			&span.ScopeName,
			&span.ScopeVersion,
			&eventTimes,
			&eventNames,
			&eventAttributes,
			&linkTraceIDs,
			&linkSpanIDs,
			&linkAttributes,
			&size,
		); err != nil {
			return nil, nil, fmt.Errorf("scan trace span: %w", err)
		}
		span.StartTime = timestamppb.New(timestamp)
		span.Events = spanEvents(eventTimes, eventNames, eventAttributes)
		span.Links = spanLinks(linkTraceIDs, linkSpanIDs, linkAttributes)
		if proto.Size(span) > maxSpanBytes {
			omitDetails(span)
		}
		spans, spanBytes = append(spans, span), append(spanBytes, size)
	}
	if err = rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("trace rows iteration: %w", err)
	}
	return spans, spanBytes, nil
}

func omitDetails(span *observabilityv1.TraceSpan) {
	span.StatusMessage, span.ResourceAttributes, span.SpanAttributes = "", nil, nil
	span.Events, span.Links = nil, nil
	span.DetailsOmitted = true
}

// traceBounds names the trace's lookup row count and span time range "trace" in a WITH clause. The lookup
// stores whole seconds, so the range ends one second after its End.
func traceBounds(req *observabilityv1.GetTraceRequest, b binder) string {
	where := append(traceScope(req.GetScope(), b), "TraceId = "+b.str(req.GetParams().GetTraceId()))
	return "WITH (SELECT (count(), toDateTime64(min(Start), 9), toDateTime64(max(End) + 1, 9)) " +
		"FROM otel_traces_trace_id_ts WHERE " + strings.Join(where, " AND ") + ") AS trace"
}

const spanColumns = "Timestamp, TraceId, SpanId, ParentSpanId, SpanName, SpanKind, ServiceName, " +
	"Duration, StatusCode, StatusMessage, WorkspaceId, EnvironmentId, ResourceId, ResourceAttributes, " +
	"SpanAttributes, ScopeName, ScopeVersion, Events.Timestamp, Events.Name, Events.Attributes, " +
	"Links.TraceId, Links.SpanId, Links.Attributes"

// spanOrder puts the root first, then the earliest spans, and picks which stored copy of a span is returned.
const spanOrder = " ORDER BY ParentSpanId != '', Timestamp, SpanId, _block_number, _block_offset"

// traceRows selects the trace's rows, given traceBounds in the WITH clause.
func traceRows(req *observabilityv1.GetTraceRequest, b binder) string {
	return "FROM otel_traces WHERE " + strings.Join(append(traceScope(req.GetScope(), b),
		"TraceId = "+b.str(req.GetParams().GetTraceId()),
		"Timestamp >= trace.2 AND Timestamp < trace.3",
	), " AND ")
}

// parallelRead splits a read of 32,768 rows or more over threads; an ordinary trace is below the default.
const parallelRead = "merge_tree_min_rows_for_concurrent_read = 32768, " +
	"merge_tree_min_bytes_for_concurrent_read = 4194304"

// buildGetTraceQuery picks rows by narrow columns, one past maxTraceSpans or maxReadBytes, and reads those whole.
func buildGetTraceQuery(req *observabilityv1.GetTraceRequest, timeout time.Duration) (string, []any) {
	b := &positionalBinder{}
	query := traceBounds(req, b) + " SELECT " + spanColumns + ", SpanBytes " + traceRows(req, b) +
		" AND " + partPositionColumns + ` IN (
 SELECT Position FROM (
  SELECT ` + partPositionColumns + " AS Position, sum(least(SpanBytes, " + b.num(maxSpanBytes) + `))
   OVER (` + strings.TrimSpace(spanOrder) + ` ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING) AS BytesBefore
  FROM (SELECT ParentSpanId, Timestamp, SpanId, _block_number, _block_offset, SpanBytes ` +
		traceRows(req, b) + spanOrder + " LIMIT 1 BY SpanId LIMIT " + b.num(maxTraceSpans+1) + `)
 ) WHERE BytesBefore <= ` + b.num(maxReadBytes) + `
)` + spanOrder + fmt.Sprintf(" SETTINGS max_execution_time = %d, %s", int(timeout.Seconds()), parallelRead)
	return query, b.args
}

// linkedToLimit caps GetTraceResponse.linked_to, as the proto documents.
const linkedToLimit = 100

// linkedTo returns the stored spans of other traces that the trace's spans link to, for the first
// linkedToLimit distinct targets in span and link order, and whether more targets exist.
func (c *Client) linkedTo(
	ctx context.Context,
	req *observabilityv1.GetTraceRequest,
) ([]*observabilityv1.TraceLinkTarget, bool, error) {
	query, args := buildLinkedToQuery(req, c.queryTimeout)
	rows, err := c.query(ctx, "GetTraceLinkedTo", query, args...)
	if err != nil {
		return nil, false, fmt.Errorf("clickhouse linked-to query: %w", err)
	}
	defer rows.Close()
	var linkedTo []*observabilityv1.TraceLinkTarget
	truncated := false
	for rows.Next() {
		span := &observabilityv1.TraceLinkTarget{}
		var position uint64
		var timestamp time.Time
		if err := rows.Scan(
			&position,
			&span.TraceId,
			&span.SpanId,
			&span.Name,
			&span.ServiceName,
			&timestamp,
			&span.DurationNanos,
			&span.StatusCode,
		); err != nil {
			return nil, false, fmt.Errorf("scan linked span: %w", err)
		}
		if position > linkedToLimit {
			truncated = true
			continue
		}
		// A target without a stored span in scope joins an empty row.
		if span.GetTraceId() == "" {
			continue
		}
		span.StartTime = timestamppb.New(timestamp)
		linkedTo = append(linkedTo, span)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("linked-to rows iteration: %w", err)
	}
	return linkedTo, truncated, nil
}

// buildLinkedToQuery numbers the distinct link targets in other traces by the span and link that first
// names them, keeps one past linkedToLimit to tell whether more exist, and joins each to its stored span.
func buildLinkedToQuery(req *observabilityv1.GetTraceRequest, timeout time.Duration) (string, []any) {
	b := &positionalBinder{}
	traceID := req.GetParams().GetTraceId()
	bounds := traceBounds(req, b)
	links := append(traceScope(req.GetScope(), b),
		"TraceId = "+b.str(traceID),
		"Timestamp >= trace.2 AND Timestamp < trace.3",
		// A link without both IDs names no span.
		"LinkTraceId NOT IN ('', "+b.str(traceID)+")",
		"LinkSpanId != ''",
	)
	limit := b.num(linkedToLimit + 1)
	// idx_trace_id selects the target traces' granules.
	stored := append(traceScope(req.GetScope(), b),
		"TraceId IN (SELECT LinkTraceId FROM targets)",
		"(TraceId, SpanId) IN (SELECT LinkTraceId, LinkSpanId FROM targets)",
	)
	query := bounds + `, targets AS (
 SELECT LinkTraceId, LinkSpanId, row_number() OVER (ORDER BY min((Timestamp, SpanId, LinkIndex))) AS Position
 FROM otel_traces ARRAY JOIN ` + "`Links.TraceId` AS LinkTraceId, `Links.SpanId` AS LinkSpanId, " +
		"arrayEnumerate(`Links.TraceId`) AS LinkIndex" + `
 WHERE ` + strings.Join(links, " AND ") + `
 GROUP BY LinkTraceId, LinkSpanId ORDER BY Position LIMIT ` + limit + `)
SELECT t.Position, s.TraceId, s.SpanId, s.SpanName, s.ServiceName, s.Timestamp, s.Duration, s.StatusCode
FROM targets AS t LEFT JOIN (
 SELECT TraceId, SpanId, SpanName, ServiceName, Timestamp, Duration, StatusCode FROM otel_traces
 WHERE ` + strings.Join(stored, " AND ") + spanOrder + ` LIMIT 1 BY TraceId, SpanId
) AS s ON s.TraceId = t.LinkTraceId AND s.SpanId = t.LinkSpanId
ORDER BY s.Timestamp ASC, s.TraceId ASC, s.SpanId ASC` +
		fmt.Sprintf(" SETTINGS max_execution_time = %d", int(timeout.Seconds()))
	return query, b.args
}

// linkedFromLimit caps GetTraceResponse.linked_from, as the proto documents.
const linkedFromLimit = 100

// linkedFrom returns the first linkedFromLimit spans of other traces that link to the trace, and
// whether more exist. A link points back in time, so only spans from the trace's start on can hold one.
func (c *Client) linkedFrom(
	ctx context.Context,
	req *observabilityv1.GetTraceRequest,
) ([]*observabilityv1.TraceLinkedFrom, bool, error) {
	query, args := buildLinkedFromQuery(req, c.queryTimeout)
	rows, err := c.query(ctx, "GetTraceLinkedFrom", query, args...)
	if err != nil {
		return nil, false, fmt.Errorf("clickhouse linked-from query: %w", err)
	}
	defer rows.Close()
	var linkedFrom []*observabilityv1.TraceLinkedFrom
	for rows.Next() {
		span := &observabilityv1.TraceLinkedFrom{}
		var timestamp time.Time
		if err := rows.Scan(
			&span.TargetSpanId,
			&span.TraceId,
			&span.SpanId,
			&span.Name,
			&span.ServiceName,
			&timestamp,
			&span.DurationNanos,
			&span.StatusCode,
		); err != nil {
			return nil, false, fmt.Errorf("scan linking span: %w", err)
		}
		span.StartTime = timestamppb.New(timestamp)
		linkedFrom = append(linkedFrom, span)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("linked-from rows iteration: %w", err)
	}
	if len(linkedFrom) > linkedFromLimit {
		return linkedFrom[:linkedFromLimit], true, nil
	}
	return linkedFrom, false, nil
}

func buildLinkedFromQuery(req *observabilityv1.GetTraceRequest, timeout time.Duration) (string, []any) {
	b := &positionalBinder{}
	traceID := req.GetParams().GetTraceId()
	bounds := traceBounds(req, b)
	where := append(traceScope(req.GetScope(), b),
		"has(`Links.TraceId`, "+b.str(traceID)+")",
		"LinkTraceId = "+b.str(traceID),
		"TraceId != "+b.str(traceID),
		"trace.1 > 0",
		"Timestamp >= trace.2",
	)
	// LIMIT 1 BY keeps the earliest copy of a span stored more than once, and one of its links to each target.
	query := bounds + " SELECT LinkSpanId, TraceId, SpanId, SpanName, ServiceName, Timestamp, Duration, " +
		"StatusCode FROM otel_traces ARRAY JOIN `Links.TraceId` AS LinkTraceId, `Links.SpanId` AS LinkSpanId " +
		"WHERE " + strings.Join(where, " AND ") +
		" ORDER BY Timestamp ASC, TraceId ASC, SpanId ASC, LinkSpanId ASC LIMIT 1 BY TraceId, SpanId, LinkSpanId" +
		" LIMIT " + b.num(linkedFromLimit+1) +
		fmt.Sprintf(" SETTINGS max_execution_time = %d", int(timeout.Seconds()))
	return query, b.args
}

// spanEvents zips the Events nested columns, whose arrays ClickHouse keeps equal in length.
func spanEvents(times []time.Time, names []string, attributes []map[string]string) []*observabilityv1.TraceSpanEvent {
	events := make([]*observabilityv1.TraceSpanEvent, len(names))
	for i, name := range names {
		events[i] = &observabilityv1.TraceSpanEvent{
			Name:       name,
			Timestamp:  timestamppb.New(times[i]),
			Attributes: attributes[i],
		}
	}
	return events
}

// spanLinks zips the Links nested columns, whose arrays ClickHouse keeps equal in length.
func spanLinks(traceIDs, spanIDs []string, attributes []map[string]string) []*observabilityv1.TraceSpanLink {
	links := make([]*observabilityv1.TraceSpanLink, len(traceIDs))
	for i, traceID := range traceIDs {
		links[i] = &observabilityv1.TraceSpanLink{
			TraceId:    traceID,
			SpanId:     spanIDs[i],
			Attributes: attributes[i],
		}
	}
	return links
}
