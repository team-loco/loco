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
	query := "SELECT TraceId, argMin(tuple(SpanName, ServiceName, ResourceId, " +
		"toUInt32OrZero(SpanAttributes[" + b.str("http.response.status_code") + "]), " +
		"coalesce(nullIf(SpanAttributes[" + b.str(httpRouteAttribute) + "], " + b.str("") +
		"), SpanAttributes[" + b.str(urlPathAttribute) + "]), " +
		"multiIf(SpanAttributes[" + b.str(httpRouteAttribute) + "] != " + b.str("") + ", " + b.str(httpRouteAttribute) +
		", SpanAttributes[" + b.str(urlPathAttribute) + "] != " + b.str("") + ", " +
		b.str(urlPathAttribute) + ", " + b.str("") + ")), " +
		"tuple(ParentSpanId != '', Timestamp, SpanId)) AS root, min(Timestamp) AS start_time, " +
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
	return ", argMin(tuple(ResourceAttributes, SpanAttributes), tuple(ParentSpanId != '', Timestamp, SpanId)) " +
		"AS root_attributes"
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

func (c *Client) ListTraces(
	ctx context.Context,
	req *observabilityv1.ListTracesRequest,
	filter TraceFilter,
	limit int32,
) (*observabilityv1.ListTracesResponse, error) {
	b := &positionalBinder{}
	params := req.GetParams()
	query := buildTraceSummaryQuery(req.GetScope(), params, params, filter, b)
	settings := fmt.Sprintf(" SETTINGS max_execution_time = %d", int(c.queryTimeout.Seconds()))
	summaryQuery, summaryArgs := query, slices.Clone(b.args)
	sort, sortType := "toUnixTimestamp64Nano(start_time)", traceSortTimestamp
	switch params.GetOrderBy() {
	case observabilityv1.TraceOrder_TRACE_ORDER_DURATION:
		sort, sortType = "duration_nanos", traceSortUnsigned
	case observabilityv1.TraceOrder_TRACE_ORDER_OPERATION:
		sort, sortType = "root.1", traceSortText
	case observabilityv1.TraceOrder_TRACE_ORDER_RESOURCE:
		sort, sortType = "root.2", traceSortText
		if len(filter.Resources) > 0 {
			choices := make([]string, 0, 2*len(filter.Resources)+1)
			for _, resource := range filter.Resources {
				choices = append(choices, "root.3 = "+b.str(resource.ID)+
					" AND root.2 = concat('resource-', root.3)", b.str(resource.Name))
			}
			sort = "multiIf(" + strings.Join(append(choices, sort), ", ") + ")"
		}
	case observabilityv1.TraceOrder_TRACE_ORDER_STATUS:
		sort, sortType = "root.4", traceSortUnsigned
	case observabilityv1.TraceOrder_TRACE_ORDER_SPAN_COUNT:
		sort, sortType = "span_count", traceSortUnsigned
	}
	cursor, err := decodeTraceCursor(params, sortType)
	if err != nil {
		return nil, err
	}
	direction := " ASC"
	if params.GetDescending() || params.GetOrderBy() == observabilityv1.TraceOrder_TRACE_ORDER_UNSPECIFIED {
		direction = " DESC"
	}
	columns := "TraceId, root.1, root.2, root.3, start_time, duration_nanos, status, span_count, root.4, root.5, " +
		"platform_components, root.6"
	if wantsAttributes(params) {
		columns += ", attributes, attribute_names"
	}
	query = "WITH trace_summaries AS (" + query + ") SELECT *, " + sort + " AS sort_value" +
		rootAttributeColumns(params, b) + " FROM trace_summaries"
	if params.GetIncludeTotalCount() {
		// Count the whole matching range before seeking past the previous page.
		query = "SELECT *, count() OVER () AS total_count FROM (" + query + ")"
		columns += ", total_count"
	}
	query = "SELECT " + columns + ", toString(sort_value) FROM (" + query + ")"
	if cursor != nil {
		comparison := ">"
		if direction == " DESC" {
			comparison = "<"
		}
		query += " WHERE sort_value " + comparison + " CAST(" + b.str(cursor.value) + " AS " + sortType + ")" +
			" OR (sort_value = CAST(" + b.str(cursor.value) + " AS " + sortType + ") AND TraceId > " + b.str(cursor.trace) + ")"
	}
	query += " ORDER BY sort_value" + direction + ", TraceId ASC LIMIT ?" + settings
	b.args = append(b.args, limit+pageLookahead)
	rows, err := c.query(ctx, "ListTraces", query, b.args...)
	if err != nil {
		return nil, fmt.Errorf("query trace summaries: %w", err)
	}
	defer rows.Close()
	summaries := make([]*observabilityv1.TraceSummary, 0)
	var lastValue string
	var total uint64
	for rows.Next() {
		var id, name, service, resource, path, pathSource string
		var components, attributeNames []string
		var attributes map[string]string
		var status int32
		var httpStatus uint32
		var start time.Time
		var duration, count uint64
		var value string
		dest := []any{
			&id,
			&name,
			&service,
			&resource,
			&start,
			&duration,
			&status,
			&count,
			&httpStatus,
			&path,
			&components,
			&pathSource,
		}
		if wantsAttributes(params) {
			dest = append(dest, &attributes, &attributeNames)
		}
		if params.GetIncludeTotalCount() {
			dest = append(dest, &total)
		}
		dest = append(dest, &value)
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("scan trace summary: %w", err)
		}
		summaries = append(summaries, &observabilityv1.TraceSummary{
			TraceId:                id,
			RootSpanName:           name,
			ServiceName:            service,
			ResourceId:             resource,
			StartTime:              timestamppb.New(start),
			DurationNanos:          duration,
			Status:                 observabilityv1.TraceStatus(status),
			SpanCount:              count,
			HttpStatusCode:         httpStatus,
			HttpPath:               path,
			PlatformComponents:     components,
			HttpPathSource:         pathSource,
			Attributes:             attributes,
			AvailableAttributeKeys: attributeNames,
		})
		if int32(len(summaries)) == limit {
			lastValue = value
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("trace summary rows: %w", err)
	}
	response := &observabilityv1.ListTracesResponse{Summaries: summaries}
	if int32(len(summaries)) > limit {
		response.Summaries = summaries[:limit]
		response.NextPageToken = encodeTraceCursor(params, summaries[limit-1].GetTraceId(), lastValue)
	}
	// A page past the end has no rows to carry the total.
	pastEnd := len(summaries) == 0 && cursor != nil
	if params.GetIncludeTotalCount() && pastEnd {
		err := c.scanRow(ctx, "CountTraces", "SELECT count() FROM ("+summaryQuery+")"+settings, summaryArgs, &total)
		if err != nil {
			return nil, fmt.Errorf("count trace summaries: %w", err)
		}
	}
	response.TotalCount = total
	return response, nil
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
