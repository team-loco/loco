package clickhouse

import (
	"context"
	"errors"
	"fmt"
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
// buckets apart. It creates no path metric series at ingest. bucketNames maps each bucket among the
// request's resources to its S3 name: the route every bucket shares writes their records outside every
// workspace, with the bucket's name as their resource.
// limits bounds the full resource/region/path/time aggregation, not just rows returned after aggregation.
func (c *Client) QueryRequestMetrics(
	ctx context.Context,
	req *observabilityv1.QueryRequestMetricsRequest,
	bucketNames map[string]string,
	limits RequestMetricsLimits,
) (*observabilityv1.QueryRequestMetricsResponse, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, c.queryTimeout, ErrRequestMetricsTooBroad)
	defer cancel()
	query, args := requestMetricsQuery(
		req,
		requestScopes(req, bucketNames),
		limits,
		int(math.Ceil(c.queryTimeout.Seconds())),
	)
	rows, err := c.query(ctx, "QueryRequestMetrics", query, args...)
	if err != nil {
		return nil, fmt.Errorf("query request metrics: %w", requestMetricsError(ctx, err))
	}
	defer rows.Close()
	resources := make(map[string]string, len(bucketNames))
	for id, name := range bucketNames {
		resources[name] = id
	}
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
			&bucket.ServerErrors,
			&quantiles,
			&bucket.ClientErrors,
			&bucket.BytesIn,
			&bucket.BytesOut,
			&ttfb,
		); err != nil {
			return nil, fmt.Errorf("scan request metrics: %w", err)
		}
		if id, ok := resources[bucket.GetResourceId()]; ok {
			bucket.ResourceId = id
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

// requestScope selects the gateway records of some resources by the tenancy they carry.
type requestScope struct {
	workspaceID, environmentID string
	resourceIDs                []string
}

// bucket reports whether the scope holds buckets, whose records carry no workspace.
func (s requestScope) bucket() bool {
	return s.workspaceID == ""
}

// bucketTraffic is the 4xx count, request and response bytes and time to first byte of a bucket's requests.
const bucketTraffic = `countIf(toUInt16OrZero(LogAttributes['response_code']) BETWEEN 400 AND 499),
 sum(toUInt64OrZero(LogAttributes['bytes_received'])), sum(toUInt64OrZero(LogAttributes['bytes_sent'])),
 quantilesTDigest(0.5, 0.95)(toFloat64OrNull(LogAttributes['response_duration']))`

// requestScopes are the request's services, whose records carry their workspace, environment and ID,
// and its buckets, whose records carry neither workspace nor environment and their S3 name as ID.
func requestScopes(req *observabilityv1.QueryRequestMetricsRequest, bucketNames map[string]string) []requestScope {
	services := requestScope{workspaceID: req.GetWorkspaceId(), environmentID: req.GetEnvironmentId()}
	var buckets requestScope
	for _, id := range req.GetResourceIds() {
		if name, ok := bucketNames[id]; ok {
			buckets.resourceIDs = append(buckets.resourceIDs, name)
		} else {
			services.resourceIDs = append(services.resourceIDs, id)
		}
	}
	return slices.DeleteFunc([]requestScope{services, buckets}, func(scope requestScope) bool {
		return len(scope.resourceIDs) == 0
	})
}

func requestMetricsQuery(
	req *observabilityv1.QueryRequestMetricsRequest,
	scopes []requestScope,
	limits RequestMetricsLimits,
	timeout int,
) (string, []any) {
	b := &positionalBinder{}
	tenancy := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		tenancy = append(tenancy, "("+workspaceColumn+" = "+b.str(scope.workspaceID)+
			" AND "+environmentColumn+" = "+b.str(scope.environmentID)+
			" AND "+columnIn(resourceColumn, scope.resourceIDs, b)+")")
	}
	filters := []string{
		"(" + strings.Join(tenancy, " OR ") + ")",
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
	// Only buckets report 4xx, bytes and time to first byte; a read of services alone skips their cost.
	traffic := "toUInt64(0), toUInt64(0), toUInt64(0), [nan, nan]"
	if slices.ContainsFunc(scopes, requestScope.bucket) {
		traffic = bucketTraffic
	}
	query := fmt.Sprintf(
		`SELECT ResourceId AS resource,
 toInt64(toUnixTimestamp(toStartOfInterval(Timestamp, INTERVAL %d SECOND))) AS bucket,
 ResourceAttributes['loco.region'] AS region, `+path+` AS path,
 count(), countIf(toUInt16OrZero(LogAttributes['response_code']) BETWEEN 500 AND 599),
 quantilesTDigest(0.5, 0.95, 0.99)(toFloat64OrNull(LogAttributes['duration'])), `+traffic+`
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
