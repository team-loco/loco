package clickhouse

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	httpRouteAttribute = "http.route"
	urlPathAttribute   = "url.path"
	traceSortTimestamp = "Int64"
	traceSortUnsigned  = "UInt64"
	traceSortText      = "String" //nolint:usestdlibvars // ClickHouse type name, not a Go constant kind.
)

// timeRange is the range ListTracesParams and QueryTraceBucketsParams share.
type timeRange interface {
	GetStartTime() *timestamppb.Timestamp
	GetEndTime() *timestamppb.Timestamp
}

// traceDurationSQL is the time from the earliest start to the latest end of a group of spans, in nanoseconds.
const traceDurationSQL = "toUInt64(max(toInt128(toUnixTimestamp64Nano(Timestamp)) + Duration) - " +
	"toInt128(toUnixTimestamp64Nano(min(Timestamp))))"

// rootFirst orders a trace's spans with the root first, then the earliest.
const rootFirst = "tuple(ParentSpanId != '', Timestamp, SpanId)"

// buildTraceSummaryQuery summarizes the traces of the scope's spans in the range that match filter,
// binding every value through b. list adds ListTraces' trace IDs and the root span's attribute maps
// as root_attributes when it asks for attribute columns; nil adds neither.
func buildTraceSummaryQuery(
	scope *observabilityv1.Scope,
	window timeRange,
	list *observabilityv1.ListTracesParams,
	filter TraceFilter,
	b *positionalBinder,
) string {
	spans := func() string {
		where := traceScope(scope, b)
		if len(list.GetTraceIds()) > 0 {
			where = append(where, columnIn("TraceId", list.GetTraceIds(), b))
		}
		return strings.Join(append(where,
			"Timestamp >= fromUnixTimestamp64Nano("+b.num(window.GetStartTime().AsTime().UnixNano())+")",
			"Timestamp <= fromUnixTimestamp64Nano("+b.num(window.GetEndTime().AsTime().UnixNano())+")",
		), " AND ")
	}
	query := "SELECT TraceId, argMin(tuple(SpanName, ServiceName, ResourceId), " + rootFirst + ") AS root, " +
		"argMin(tuple(toUInt32OrZero(SpanAttributes[" + b.str("http.response.status_code") + "]), " +
		"coalesce(nullIf(SpanAttributes[" + b.str(httpRouteAttribute) + "], " + b.str("") +
		"), SpanAttributes[" + b.str(urlPathAttribute) + "]), " +
		"multiIf(SpanAttributes[" + b.str(httpRouteAttribute) + "] != " + b.str("") + ", " + b.str(httpRouteAttribute) +
		", SpanAttributes[" + b.str(urlPathAttribute) + "] != " + b.str("") + ", " +
		b.str(urlPathAttribute) + ", " + b.str("") + ")), " +
		rootFirst + ") AS root_http, min(Timestamp) AS start_time, max(Timestamp) AS last_start, " +
		traceDurationSQL + " AS duration_nanos, " +
		"if(countIf(StatusCode = " + b.str(ptrace.StatusCodeError.String()) + ") > 0, toInt32(" +
		b.num(int64(observabilityv1.TraceStatus_TRACE_STATUS_ERROR)) + "), toInt32(" +
		b.num(int64(observabilityv1.TraceStatus_TRACE_STATUS_OK)) + ")) AS status, " +
		"uniqExact(SpanId) AS span_count, " +
		"arraySort(groupUniqArrayIf(ResourceAttributes[" + b.str(platformComponentAttribute) + "], " +
		"ResourceAttributes[" + b.str(platformComponentAttribute) + "] != " + b.str("") + ")) AS platform_components" +
		rootAttributeMaps(list) + " FROM otel_traces WHERE " + spans() + " GROUP BY TraceId"
	if filter.Query != nil {
		query += " HAVING " + traceFilterSQL(filter.Query, filter.Resources, spans, b)
	}
	return query
}

func wantsAttributes(list *observabilityv1.ListTracesParams) bool {
	return len(list.GetAttributeKeys()) > 0 || list.GetIncludeAttributeKeys()
}

// rootAttributeMaps picks the root span's resource and span attribute maps for each trace.
func rootAttributeMaps(list *observabilityv1.ListTracesParams) string {
	if !wantsAttributes(list) {
		return ""
	}
	return ", argMin(tuple(ResourceAttributes, SpanAttributes), " + rootFirst + ") AS root_attributes"
}

// rootAttributeColumns reads the requested values and the attribute names from root_attributes, once
// per trace.
func rootAttributeColumns(list *observabilityv1.ListTracesParams, b *positionalBinder) string {
	if !wantsAttributes(list) {
		return ""
	}
	attributes := "CAST(map() AS Map(String, String))"
	if keys := list.GetAttributeKeys(); len(keys) > 0 {
		selected := func(source string) string {
			return "mapFilter((key, value) -> " + columnIn("key", keys, b) + ", " + source + ")"
		}
		// mapUpdate keeps the second map's value, so a span attribute wins over a resource attribute.
		attributes = "mapUpdate(" + selected("root_attributes.1") + ", " + selected("root_attributes.2") + ")"
	}
	names := "CAST([] AS Array(String))"
	if list.GetIncludeAttributeKeys() {
		names = "arraySort(arrayDistinct(arrayConcat(mapKeys(root_attributes.1), mapKeys(root_attributes.2))))"
	}
	return ", " + attributes + " AS attributes, " + names + " AS attribute_names"
}

// ErrInvalidTracePageToken rejects a ListTraces page_token no response returned.
var ErrInvalidTracePageToken = errors.New("invalid trace page token")

// ListTraces picks the page's traces from the columns the filter and order need, then summarizes only those.
func (c *Client) ListTraces(
	ctx context.Context,
	req *observabilityv1.ListTracesRequest,
	filter TraceFilter,
	limit int32,
) (*observabilityv1.ListTracesResponse, error) {
	picked, total, err := c.pickTraces(ctx, req, filter, limit)
	if err != nil {
		return nil, err
	}
	response := &observabilityv1.ListTracesResponse{TotalCount: total}
	if int32(len(picked)) > limit {
		picked = picked[:limit]
		last := picked[limit-1]
		response.NextPageToken = encodeTraceCursor(req.GetParams(), last.id, last.sortValue)
	}
	response.Summaries, err = c.summarizeTraces(ctx, req, picked)
	return response, err
}

// pickedTrace is a trace of a page, with the start times of its first and last span in the range.
type pickedTrace struct {
	id, sortValue string
	first, last   time.Time
}

// traceSort is the SQL a page is ordered by and its ClickHouse type.
func traceSort(order observabilityv1.TraceOrder, resources []ResourceName, b binder) (string, string) {
	switch order {
	case observabilityv1.TraceOrder_TRACE_ORDER_DURATION:
		return "duration_nanos", traceSortUnsigned
	case observabilityv1.TraceOrder_TRACE_ORDER_OPERATION:
		return "root.1", traceSortText
	case observabilityv1.TraceOrder_TRACE_ORDER_RESOURCE:
		if len(resources) == 0 {
			return "root.2", traceSortText
		}
		choices := make([]string, 0, 2*len(resources)+1)
		for _, resource := range resources {
			choices = append(choices, "root.3 = "+b.str(resource.ID)+
				" AND root.2 = concat('resource-', root.3)", b.str(resource.Name))
		}
		return "multiIf(" + strings.Join(append(choices, "root.2"), ", ") + ")", traceSortText
	case observabilityv1.TraceOrder_TRACE_ORDER_STATUS:
		return "root_http.1", traceSortUnsigned
	case observabilityv1.TraceOrder_TRACE_ORDER_SPAN_COUNT:
		return "span_count", traceSortUnsigned
	}
	return "toUnixTimestamp64Nano(start_time)", traceSortTimestamp
}

// pickTraces returns the page's traces in order, with up to pageLookahead more, and the total when asked for.
func (c *Client) pickTraces(
	ctx context.Context,
	req *observabilityv1.ListTracesRequest,
	filter TraceFilter,
	limit int32,
) ([]pickedTrace, uint64, error) {
	b := &positionalBinder{}
	params := req.GetParams()
	summaries := buildTraceSummaryQuery(req.GetScope(), params, params, filter, b)
	settings := fmt.Sprintf(" SETTINGS max_execution_time = %d", int(c.queryTimeout.Seconds()))
	countArgs := slices.Clone(b.args)
	sort, sortType := traceSort(params.GetOrderBy(), filter.Resources, b)
	cursor, err := decodeTraceCursor(params, sortType)
	if err != nil {
		return nil, 0, err
	}
	direction, comparison := " ASC", ">"
	if params.GetDescending() || params.GetOrderBy() == observabilityv1.TraceOrder_TRACE_ORDER_UNSPECIFIED {
		direction, comparison = " DESC", "<"
	}
	columns := "TraceId, toString(sort_value), start_time, last_start"
	query := "WITH trace_summaries AS (" + summaries + ") SELECT TraceId, start_time, last_start, " + sort +
		" AS sort_value FROM trace_summaries"
	if params.GetIncludeTotalCount() {
		// Count the whole matching range before seeking past the previous page.
		query = "SELECT *, count() OVER () AS total_count FROM (" + query + ")"
		columns += ", total_count"
	}
	query = "SELECT " + columns + " FROM (" + query + ")"
	if cursor != nil {
		query += " WHERE sort_value " + comparison + " CAST(" + b.str(cursor.value) + " AS " + sortType + ")" +
			" OR (sort_value = CAST(" + b.str(cursor.value) + " AS " + sortType + ") AND TraceId > " + b.str(cursor.trace) + ")"
	}
	query += " ORDER BY sort_value" + direction + ", TraceId ASC LIMIT " + b.num(int64(limit+pageLookahead)) + settings
	rows, err := c.query(ctx, "ListTraces", query, b.args...)
	if err != nil {
		return nil, 0, fmt.Errorf("query trace page: %w", err)
	}
	defer rows.Close()
	var picked []pickedTrace
	var total uint64
	for rows.Next() {
		var trace pickedTrace
		dest := []any{&trace.id, &trace.sortValue, &trace.first, &trace.last}
		if params.GetIncludeTotalCount() {
			dest = append(dest, &total)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, 0, fmt.Errorf("scan trace page: %w", err)
		}
		picked = append(picked, trace)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("trace page rows: %w", err)
	}
	// A page past the end has no rows to carry the total.
	pastEnd := len(picked) == 0 && cursor != nil
	if params.GetIncludeTotalCount() && pastEnd {
		err := c.scanRow(ctx, "CountTraces", "SELECT count() FROM ("+summaries+")"+settings, countArgs, &total)
		if err != nil {
			return nil, 0, fmt.Errorf("count trace summaries: %w", err)
		}
	}
	return picked, total, nil
}

// summarizeTraces returns the picked traces' summaries in the same order, without those deleted since.
func (c *Client) summarizeTraces(
	ctx context.Context,
	req *observabilityv1.ListTracesRequest,
	picked []pickedTrace,
) ([]*observabilityv1.TraceSummary, error) {
	if len(picked) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(picked))
	first, last := picked[0].first, picked[0].last
	for _, trace := range picked {
		ids = append(ids, trace.id)
		if trace.first.Before(first) {
			first = trace.first
		}
		if trace.last.After(last) {
			last = trace.last
		}
	}
	params := &observabilityv1.ListTracesParams{
		StartTime:            timestamppb.New(first),
		EndTime:              timestamppb.New(last),
		TraceIds:             ids,
		AttributeKeys:        req.GetParams().GetAttributeKeys(),
		IncludeAttributeKeys: req.GetParams().GetIncludeAttributeKeys(),
	}
	b := &positionalBinder{}
	query := "WITH trace_summaries AS (" + buildTraceSummaryQuery(req.GetScope(), params, params, TraceFilter{}, b) +
		") SELECT TraceId, root.1, root.2, root.3, start_time, duration_nanos, status, span_count, root_http.1, " +
		"root_http.2, root_http.3, platform_components" + rootAttributeColumns(params, b) + " FROM trace_summaries" +
		fmt.Sprintf(" SETTINGS max_execution_time = %d", int(c.queryTimeout.Seconds()))
	rows, err := c.query(ctx, "SummarizeTraces", query, b.args...)
	if err != nil {
		return nil, fmt.Errorf("query trace summaries: %w", err)
	}
	defer rows.Close()
	byID := make(map[string]*observabilityv1.TraceSummary, len(picked))
	for rows.Next() {
		summary := &observabilityv1.TraceSummary{}
		var start time.Time
		var status int32
		dest := []any{
			&summary.TraceId,
			&summary.RootSpanName,
			&summary.ServiceName,
			&summary.ResourceId,
			&start,
			&summary.DurationNanos,
			&status,
			&summary.SpanCount,
			&summary.HttpStatusCode,
			&summary.HttpPath,
			&summary.HttpPathSource,
			&summary.PlatformComponents,
		}
		if wantsAttributes(params) {
			dest = append(dest, &summary.Attributes, &summary.AvailableAttributeKeys)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("scan trace summary: %w", err)
		}
		summary.StartTime = timestamppb.New(start)
		summary.Status = observabilityv1.TraceStatus(status)
		byID[summary.GetTraceId()] = summary
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("trace summary rows: %w", err)
	}
	summaries := make([]*observabilityv1.TraceSummary, 0, len(picked))
	for _, id := range ids {
		if summary, ok := byID[id]; ok {
			summaries = append(summaries, summary)
		}
	}
	return summaries, nil
}

type traceCursor struct {
	trace string
	value string
}

func encodeTraceCursor(req *observabilityv1.ListTracesParams, trace, value string) string {
	return base64.RawURLEncoding.EncodeToString(
		[]byte(fmt.Sprintf("%d:%t:%s:%s", req.GetOrderBy(), req.GetDescending(), trace, value)),
	)
}

func decodeTraceCursor(req *observabilityv1.ListTracesParams, sortType string) (*traceCursor, error) {
	if req.GetPageToken() == "" {
		return nil, nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(req.GetPageToken())
	if err != nil {
		return nil, ErrInvalidTracePageToken
	}
	parts := strings.SplitN(string(decoded), ":", 4)
	if len(parts) != 4 {
		return nil, ErrInvalidTracePageToken
	}
	if parts[0] != strconv.Itoa(int(req.GetOrderBy())) || parts[1] != strconv.FormatBool(req.GetDescending()) {
		return nil, ErrInvalidTracePageToken
	}
	trace, err := hex.DecodeString(parts[2])
	if err != nil || len(trace) != 16 {
		return nil, ErrInvalidTracePageToken
	}
	switch sortType {
	case traceSortTimestamp:
		_, err = strconv.ParseInt(parts[3], 10, 64)
	case traceSortUnsigned:
		_, err = strconv.ParseUint(parts[3], 10, 64)
	}
	if err != nil {
		return nil, ErrInvalidTracePageToken
	}
	return &traceCursor{trace: parts[2], value: parts[3]}, nil
}
