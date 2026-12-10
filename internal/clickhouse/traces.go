package clickhouse

import (
	"context"
	"fmt"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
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

func (c *Client) GetTrace(
	ctx context.Context,
	req *observabilityv1.GetTraceRequest,
) (*observabilityv1.GetTraceResponse, error) {
	lookup, query, args := buildGetTraceQueries(req, c.queryTimeout)
	var count uint64
	var start, end time.Time
	if err := c.scanRow(ctx, "LookupTrace", lookup, args, &count, &start, &end); err != nil {
		return nil, fmt.Errorf("look up trace timestamps: %w", err)
	}
	if count == 0 {
		return &observabilityv1.GetTraceResponse{}, nil
	}
	response := &observabilityv1.GetTraceResponse{}
	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() (err error) {
		response.LinkedFrom, response.LinkedFromTruncated, err = c.linkedFrom(groupCtx, req, start)
		return err
	})
	group.Go(func() (err error) {
		response.Spans, err = c.traceSpans(groupCtx, query, args, start, end)
		return err
	})
	if err := group.Wait(); err != nil {
		return nil, err
	}
	var err error
	response.LinkedTo, response.LinkedToTruncated, err = c.linkedTo(ctx, req, response.GetSpans())
	if err != nil {
		return nil, err
	}
	return response, nil
}

func (c *Client) traceSpans(
	ctx context.Context,
	query string,
	args []any,
	start, end time.Time,
) ([]*observabilityv1.TraceSpan, error) {
	// The lookup stores whole seconds, so include the fractional part of its final second.
	args = append(args, start.UnixNano(), end.Add(time.Second).UnixNano())
	rows, err := c.query(ctx, "GetTrace", query, args...)
	if err != nil {
		return nil, fmt.Errorf("clickhouse trace query: %w", err)
	}
	defer rows.Close()
	var spans []*observabilityv1.TraceSpan
	for rows.Next() {
		span := &observabilityv1.TraceSpan{}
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
		); err != nil {
			return nil, fmt.Errorf("scan trace span: %w", err)
		}
		span.StartTime = timestamppb.New(timestamp)
		span.Events = spanEvents(eventTimes, eventNames, eventAttributes)
		span.Links = spanLinks(linkTraceIDs, linkSpanIDs, linkAttributes)
		spans = append(spans, span)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("trace rows iteration: %w", err)
	}
	return spans, nil
}

// linkedToLimit caps GetTraceResponse.linked_to, as the proto documents.
const linkedToLimit = 100

// linkedTo returns the stored spans of other traces that spans link to, looking up the first
// linkedToLimit such targets, and whether more exist.
func (c *Client) linkedTo(
	ctx context.Context,
	req *observabilityv1.GetTraceRequest,
	spans []*observabilityv1.TraceSpan,
) ([]*observabilityv1.TraceLinkTarget, bool, error) {
	targets, truncated := linkTargets(req.GetParams().GetTraceId(), spans)
	if len(targets) == 0 {
		return nil, false, nil
	}
	query, args := buildLinkedToQuery(req.GetScope(), targets, c.queryTimeout)
	rows, err := c.query(ctx, "GetTraceLinkedTo", query, args...)
	if err != nil {
		return nil, false, fmt.Errorf("clickhouse linked-to query: %w", err)
	}
	defer rows.Close()
	var linkedTo []*observabilityv1.TraceLinkTarget
	for rows.Next() {
		span := &observabilityv1.TraceLinkTarget{}
		var timestamp time.Time
		if err := rows.Scan(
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
		span.StartTime = timestamppb.New(timestamp)
		linkedTo = append(linkedTo, span)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("linked-to rows iteration: %w", err)
	}
	return linkedTo, truncated, nil
}

type spanRef struct{ traceID, spanID string }

// linkTargets returns the distinct link targets in other traces, in span and link order, up to
// linkedToLimit, and whether more exist.
func linkTargets(traceID string, spans []*observabilityv1.TraceSpan) ([]spanRef, bool) {
	var targets []spanRef
	seen := map[spanRef]bool{}
	for _, span := range spans {
		for _, link := range span.GetLinks() {
			target := spanRef{link.GetTraceId(), link.GetSpanId()}
			// A link without both IDs names no span.
			if target.traceID == "" || target.spanID == "" {
				continue
			}
			if target.traceID == traceID || seen[target] {
				continue
			}
			if len(targets) == linkedToLimit {
				return targets, true
			}
			seen[target] = true
			targets = append(targets, target)
		}
	}
	return targets, false
}

// buildLinkedToQuery reads the target spans in one query; idx_trace_id selects their granules.
func buildLinkedToQuery(
	scope *observabilityv1.Scope,
	targets []spanRef,
	timeout time.Duration,
) (string, []any) {
	b := &positionalBinder{}
	where := traceScope(scope, b)
	placeholders := make([]string, len(targets))
	for i, target := range targets {
		placeholders[i] = b.str(target.traceID)
	}
	pairs := make([]string, len(targets))
	for i, target := range targets {
		pairs[i] = "(" + b.str(target.traceID) + "," + b.str(target.spanID) + ")"
	}
	where = append(where,
		"TraceId IN ("+strings.Join(placeholders, ",")+")",
		"(TraceId, SpanId) IN ("+strings.Join(pairs, ",")+")",
	)
	// DISTINCT folds a span stored more than once into one row.
	query := "SELECT DISTINCT TraceId, SpanId, SpanName, ServiceName, Timestamp, Duration, StatusCode " +
		"FROM otel_traces WHERE " + strings.Join(where, " AND ") +
		" ORDER BY Timestamp ASC, TraceId ASC, SpanId ASC" +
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
	start time.Time,
) ([]*observabilityv1.TraceLinkedFrom, bool, error) {
	query, args := buildLinkedFromQuery(req, start, c.queryTimeout)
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

func buildLinkedFromQuery(
	req *observabilityv1.GetTraceRequest,
	start time.Time,
	timeout time.Duration,
) (string, []any) {
	b := &positionalBinder{}
	traceID := req.GetParams().GetTraceId()
	where := append(traceScope(req.GetScope(), b),
		"has(`Links.TraceId`, "+b.str(traceID)+")",
		"LinkTraceId = "+b.str(traceID),
		"TraceId != "+b.str(traceID),
		"Timestamp >= fromUnixTimestamp64Nano("+b.num(start.UnixNano())+")",
	)
	// DISTINCT folds a span that links to the same target more than once into one row.
	query := "SELECT DISTINCT LinkSpanId, TraceId, SpanId, SpanName, ServiceName, Timestamp, Duration, StatusCode " +
		"FROM otel_traces ARRAY JOIN `Links.TraceId` AS LinkTraceId, `Links.SpanId` AS LinkSpanId " +
		"WHERE " + strings.Join(where, " AND ") +
		" ORDER BY Timestamp ASC, TraceId ASC, SpanId ASC, LinkSpanId ASC" +
		" LIMIT " + b.num(linkedFromLimit+1) +
		fmt.Sprintf(" SETTINGS max_execution_time = %d", int(timeout.Seconds()))
	return query, b.args
}

func buildGetTraceQueries(req *observabilityv1.GetTraceRequest, timeout time.Duration) (string, string, []any) {
	b := &positionalBinder{}
	where := append(traceScope(req.GetScope(), b), "TraceId = "+b.str(req.GetParams().GetTraceId()))
	args := b.args
	predicates := strings.Join(where, " AND ")
	settings := fmt.Sprintf(" SETTINGS max_execution_time = %d", int(timeout.Seconds()))
	lookup := "SELECT count(), min(Start), max(End) FROM otel_traces_trace_id_ts WHERE " + predicates + settings
	query := "SELECT Timestamp, TraceId, SpanId, ParentSpanId, SpanName, SpanKind, ServiceName, " +
		"Duration, StatusCode, StatusMessage, WorkspaceId, EnvironmentId, ResourceId, ResourceAttributes, " +
		"SpanAttributes, ScopeName, ScopeVersion, Events.Timestamp, Events.Name, Events.Attributes, " +
		"Links.TraceId, Links.SpanId, Links.Attributes " +
		"FROM otel_traces WHERE " + predicates +
		" AND Timestamp >= fromUnixTimestamp64Nano(?) AND Timestamp < fromUnixTimestamp64Nano(?)" +
		" ORDER BY Timestamp ASC, SpanId ASC" + settings
	return lookup, query, args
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
