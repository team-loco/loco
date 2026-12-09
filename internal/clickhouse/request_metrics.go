package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	ch "github.com/ClickHouse/clickhouse-go/v2"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	codeTooManyRequestRows = 158
	codeRequestTimeout     = 159
	codeRequestMemoryLimit = 241
	codeRequestResultLimit = 396

	// platformComponentAttribute names the Loco component, such as the gateway, that wrote a record in a
	// user's workspace; the worker's workload collector sets it.
	platformComponentAttribute = "loco.platform.component"
)

// routeTemplate replaces path segments that look like IDs with :id: numbers, UUIDs, hex strings
// of 16 or more characters, and runs of 20 or more letters and digits that contain a digit.
const rawPath = `splitByChar('?', LogAttributes['path'])[1]`

const routeTemplate = `arrayStringConcat(arrayMap(s -> if(
 match(s, '^([0-9]+|[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|[0-9a-fA-F]{16,})$')
 OR (length(s) >= 20 AND match(s, '^[A-Za-z0-9]+$') AND match(s, '[0-9]')), ':id', s),
 splitByChar('/', ` + rawPath + `)), '/')`

var ErrRequestMetricsTooBroad = errors.New("request metrics query exceeds its limits")

type RequestMetricsLimits struct {
	MaxGroups      int32
	MaxMemoryBytes int32
	MaxRowsRead    int32
}

func requestMetricsError(ctx context.Context, err error) error {
	if errors.Is(context.Cause(ctx), ErrRequestMetricsTooBroad) {
		return fmt.Errorf("%w: %w", ErrRequestMetricsTooBroad, err)
	}
	exception, ok := errors.AsType[*ch.Exception](err)
	if !ok {
		return err
	}
	switch exception.Code {
	case codeTooManyRequestRows, codeRequestTimeout, codeRequestMemoryLimit, codeRequestResultLimit:
		return fmt.Errorf("%w: %w", ErrRequestMetricsTooBroad, err)
	}

	return err
}

// QueryRequestMetrics reads the access logs Loco's gateway writes in the workspace on demand. It creates no path
// metric series at ingest.
// limits bounds the full region/path/time aggregation, not just rows returned after aggregation.
func (c *Client) QueryRequestMetrics(
	ctx context.Context,
	req *observabilityv1.QueryRequestMetricsRequest,
	limits RequestMetricsLimits,
) (*observabilityv1.QueryRequestMetricsResponse, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, c.queryTimeout, ErrRequestMetricsTooBroad)
	defer cancel()
	query, args := requestMetricsQuery(req, limits, int(math.Ceil(c.queryTimeout.Seconds())))
	rows, err := c.query(ctx, "QueryRequestMetrics", query, args...)
	if err != nil {
		return nil, fmt.Errorf("query request metrics: %w", requestMetricsError(ctx, err))
	}
	defer rows.Close()
	response := &observabilityv1.QueryRequestMetricsResponse{}
	for rows.Next() {
		bucket := &observabilityv1.RequestMetricBucket{}
		var at int64
		var quantiles []float64
		if err := rows.Scan(
			&at,
			&bucket.Region,
			&bucket.Path,
			&bucket.ResourceId,
			&bucket.Requests,
			&bucket.ServerErrors,
			&quantiles,
		); err != nil {
			return nil, fmt.Errorf("scan request metrics: %w", err)
		}
		bucket.Timestamp = timestamppb.New(time.Unix(at, 0))
		bucket.P50Millis, bucket.P95Millis, bucket.P99Millis = quantiles[0], quantiles[1], quantiles[2]
		response.Buckets = append(response.Buckets, bucket)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read request metrics: %w", requestMetricsError(ctx, err))
	}
	return response, nil
}

func requestMetricsQuery(
	req *observabilityv1.QueryRequestMetricsRequest,
	limits RequestMetricsLimits,
	timeout int,
) (string, []any) {
	b := &positionalBinder{}
	scope := req.GetScope()
	filters := logScope(LogQuery{
		WorkspaceID:   scope.GetWorkspaceId(),
		EnvironmentID: scope.GetEnvironmentId(),
		ResourceIDs:   scope.GetResourceIds(),
		Start:         req.GetStartTime().AsTime(),
	}, b)
	filters = append(filters,
		"Timestamp < fromUnixTimestamp64Nano("+b.num(req.GetEndTime().AsTime().UnixNano())+")",
		"ResourceAttributes['"+platformComponentAttribute+"'] != ''",
	)
	resource, path, quantiles := resourceColumn, "''", "[0., 0., 0.]"
	if req.GetCombineResources() {
		resource = "''"
	}
	if req.GetGroupByPath() {
		path = routeTemplate
		quantiles = "quantilesTDigest(0.5, 0.95, 0.99)(toFloat64OrNull(LogAttributes['duration']))"
		filters = append(
			filters,
			"startsWith(LogAttributes['path'], '/')",
			"isFinite(toFloat64OrNull(LogAttributes['duration']))",
			"toFloat64OrNull(LogAttributes['duration']) >= 0",
		)
	}
	if len(req.GetRegions()) > 0 {
		regions := make([]string, 0, len(req.GetRegions()))
		for _, region := range req.GetRegions() {
			regions = append(regions, b.str(region))
		}
		filters = append(filters, "ResourceAttributes['loco.region'] IN ("+strings.Join(regions, ", ")+")")
	}
	if req.GetPath() != "" {
		raw := "position(" + rawPath + ", " + b.str(req.GetPath()) + ") > 0"
		template := "position(" + routeTemplate + ", " + b.str(req.GetPath()) + ") > 0"
		filters = append(filters, "("+raw+" OR "+template+")")
	}
	query := fmt.Sprintf(
		`SELECT toInt64(toUnixTimestamp(toStartOfInterval(Timestamp, INTERVAL %d SECOND))) AS bucket,
 ResourceAttributes['loco.region'] AS region, %s AS path, %s AS resource,
 count(), countIf(toUInt16OrZero(LogAttributes['response_code']) BETWEEN 500 AND 599),
 %s
 FROM otel_logs WHERE %s
 GROUP BY bucket, region, path, resource ORDER BY bucket, region, path, resource
 SETTINGS max_execution_time = %d, max_rows_to_group_by = %d,
 max_memory_usage = %d, max_rows_to_read = %d, max_result_rows = %d,
 result_overflow_mode = 'throw', timeout_before_checking_execution_speed = 0, group_by_overflow_mode = 'throw'`,
		req.GetIntervalSeconds(),
		path, resource, quantiles,
		strings.Join(filters, " AND "),
		timeout,
		limits.MaxGroups,
		limits.MaxMemoryBytes,
		limits.MaxRowsRead,
		limits.MaxGroups,
	)
	return query, b.args
}
