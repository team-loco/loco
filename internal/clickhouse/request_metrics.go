package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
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

// QueryRequestMetrics reads the access logs Loco's gateway writes on demand, keeping each resource's
// buckets apart. It creates no path metric series at ingest. bucketHosts maps each bucket among the
// request's resources to its host: the route every bucket shares writes their records outside every
// workspace, so the host selects them.
// limits bounds the full resource/region/path/time aggregation, not just rows returned after aggregation.
func (c *Client) QueryRequestMetrics(
	ctx context.Context,
	req *observabilityv1.QueryRequestMetricsRequest,
	bucketHosts map[string]string,
	limits RequestMetricsLimits,
) (*observabilityv1.QueryRequestMetricsResponse, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, c.queryTimeout, ErrRequestMetricsTooBroad)
	defer cancel()
	query, args := requestMetricsQuery(req, bucketHosts, limits, int(math.Ceil(c.queryTimeout.Seconds())))
	rows, err := c.query(ctx, "QueryRequestMetrics", query, args...)
	if err != nil {
		return nil, fmt.Errorf("query request metrics: %w", requestMetricsError(ctx, err))
	}
	defer rows.Close()
	response := &observabilityv1.QueryRequestMetricsResponse{}
	for rows.Next() {
		bucket := &observabilityv1.RequestMetricBucket{}
		var at int64
		var quantiles, ttfb []float64
		if err := rows.Scan(
			&bucket.ResourceId,
			&at,
			&bucket.Region,
			&bucket.Path,
			&bucket.Requests,
			&bucket.ClientErrors,
			&bucket.ServerErrors,
			&quantiles,
			&bucket.BytesIn,
			&bucket.BytesOut,
			&ttfb,
		); err != nil {
			return nil, fmt.Errorf("scan request metrics: %w", err)
		}
		bucket.Timestamp = timestamppb.New(time.Unix(at, 0))
		bucket.P50Millis, bucket.P95Millis, bucket.P99Millis = quantiles[0], quantiles[1], quantiles[2]
		bucket.TtfbP50Millis, bucket.TtfbP95Millis = ttfb[0], ttfb[1]
		response.Buckets = append(response.Buckets, bucket)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read request metrics: %w", requestMetricsError(ctx, err))
	}
	return response, nil
}

// requestHost is the host a request named, without the default HTTPS port some clients send.
const requestHost = `replaceRegexpOne(LogAttributes['authority'], ':443$', '')`

func requestMetricsQuery(
	req *observabilityv1.QueryRequestMetricsRequest,
	bucketHosts map[string]string,
	limits RequestMetricsLimits,
	timeout int,
) (string, []any) {
	b := &positionalBinder{}
	// Positional arguments bind in the order the SQL names them: the resource column comes first.
	resource := requestResource(bucketHosts, b)
	filters := []string{
		requestScope(req, bucketHosts, b),
		"Timestamp >= fromUnixTimestamp64Nano(" + b.num(req.GetStartTime().AsTime().UnixNano()) + ")",
		"Timestamp <= fromUnixTimestamp64Nano(" + b.num(req.GetEndTime().AsTime().UnixNano()) + ")",
		"ResourceAttributes['" + platformComponentAttribute + "'] != ''",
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
	path := routeTemplate
	if req.GetCombinePaths() {
		path = "''"
	}
	query := fmt.Sprintf(
		`SELECT `+resource+` AS resource,
 toInt64(toUnixTimestamp(toStartOfInterval(Timestamp, INTERVAL %d SECOND))) AS bucket,
 ResourceAttributes['loco.region'] AS region, `+path+` AS path,
 count(), countIf(toUInt16OrZero(LogAttributes['response_code']) BETWEEN 400 AND 499),
 countIf(toUInt16OrZero(LogAttributes['response_code']) BETWEEN 500 AND 599),
 quantilesTDigest(0.5, 0.95, 0.99)(toFloat64OrNull(LogAttributes['duration'])),
 sum(toUInt64OrZero(LogAttributes['bytes_received'])), sum(toUInt64OrZero(LogAttributes['bytes_sent'])),
 quantilesTDigest(0.5, 0.95)(toFloat64OrNull(LogAttributes['response_duration']))
 FROM otel_logs WHERE %s AND startsWith(LogAttributes['path'], '/')
 AND isFinite(toFloat64OrNull(LogAttributes['duration'])) AND toFloat64OrNull(LogAttributes['duration']) >= 0
 GROUP BY resource, bucket, region, path ORDER BY resource, bucket, region, path
 SETTINGS max_execution_time = %d, max_rows_to_group_by = %d,
 max_memory_usage = %d, max_rows_to_read = %d, max_result_rows = %d,
 result_overflow_mode = 'throw', timeout_before_checking_execution_speed = 0, group_by_overflow_mode = 'throw'`,
		req.GetIntervalSeconds(),
		strings.Join(filters, " AND "),
		timeout,
		limits.MaxGroups,
		limits.MaxMemoryBytes,
		limits.MaxRowsRead,
		limits.MaxGroups,
	)
	return query, b.args
}

// requestResource is the resource a record counts toward: its own, or the bucket whose host it named.
func requestResource(bucketHosts map[string]string, b binder) string {
	if len(bucketHosts) == 0 {
		return resourceColumn
	}
	ids := slices.Sorted(maps.Keys(bucketHosts))
	hosts, resources := make([]string, 0, len(ids)), make([]string, 0, len(ids))
	// Positional arguments bind in the order the SQL names them: every host, then every resource.
	for _, id := range ids {
		hosts = append(hosts, b.str(bucketHosts[id]))
	}
	for _, id := range ids {
		resources = append(resources, b.str(id))
	}
	return "if(" + resourceColumn + " = '', transform(" + requestHost + ", [" + strings.Join(hosts, ", ") +
		"], [" + strings.Join(resources, ", ") + "], ''), " + resourceColumn + ")"
}

// requestScope selects the records of the request's resources: a service's carry its workspace,
// environment and resource; a bucket's carry none of them and name its host in authority.
func requestScope(req *observabilityv1.QueryRequestMetricsRequest, bucketHosts map[string]string, b binder) string {
	var services []string
	for _, id := range req.GetResourceIds() {
		if _, bucket := bucketHosts[id]; !bucket {
			services = append(services, id)
		}
	}
	var scopes []string
	if len(services) > 0 {
		scopes = append(scopes, "("+workspaceColumn+" = "+b.str(req.GetWorkspaceId())+
			" AND "+environmentColumn+" = "+b.str(req.GetEnvironmentId())+
			" AND "+columnIn(resourceColumn, services, b)+")")
	}
	if len(bucketHosts) > 0 {
		items := make([]string, 0, 2*len(bucketHosts))
		for _, id := range slices.Sorted(maps.Keys(bucketHosts)) {
			host := bucketHosts[id]
			items = append(items, b.str("authority="+host), b.str("authority="+host+":443"))
		}
		scopes = append(scopes, "("+workspaceColumn+" = '' AND "+resourceColumn+" = '' AND hasAny(LogAttributeItems, ["+
			strings.Join(items, ", ")+"]))")
	}
	return "(" + strings.Join(scopes, " OR ") + ")"
}
