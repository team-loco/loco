package clickhouse

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	regionAttribute     = "loco.region"
	sumMetricType       = "sum"
	minAggregation      = "min"
	noRecordedValueFlag = 1
)

// aggregationFunctions maps the aggregations the QueryMetricsRequest proto rule allows to their
// ClickHouse functions; update both together.
var aggregationFunctions = map[string]string{
	"avg":          "avg",
	"sum":          "sum",
	minAggregation: "min",
	"max":          "max",
	"p50":          "quantile(0.5)",
	"p95":          "quantile(0.95)",
	"p99":          "quantile(0.99)",
}

func (c *Client) QueryMetrics(
	ctx context.Context,
	req *observabilityv1.QueryMetricsRequest,
) ([]*observabilityv1.MetricSeries, error) {
	if req.GetAggregation() == "rate" {
		return c.queryTrafficMetrics(ctx, req, false)
	}
	query, args := buildMetricsQuery(req, c.queryTimeout)

	rows, err := c.query(ctx, "QueryMetrics", query, args...)
	if err != nil {
		return nil, fmt.Errorf("clickhouse metrics query: %w", err)
	}
	defer rows.Close()

	type seriesKey struct {
		resourceID  string
		group       groupKey
		rest        bool
		region      string
		metricType  string
		temporality int32
		monotonic   bool
	}
	seriesMap := make(map[seriesKey]*observabilityv1.MetricSeries)

	for rows.Next() {
		var (
			resourceID  string
			group       []string
			rest        bool
			region      string
			bucket      time.Time
			value       float64
			metricType  string
			temporality int32
			monotonic   bool
		)
		if err := rows.Scan(
			&resourceID,
			&group,
			&rest,
			&region,
			&bucket,
			&value,
			&metricType,
			&temporality,
			&monotonic,
		); err != nil {
			return nil, fmt.Errorf("scan metric row: %w", err)
		}

		key := seriesKey{
			resourceID:  resourceID,
			group:       newGroupKey(group),
			rest:        rest,
			region:      region,
			metricType:  metricType,
			temporality: temporality,
			monotonic:   monotonic,
		}
		series, ok := seriesMap[key]
		if !ok {
			series = &observabilityv1.MetricSeries{
				ResourceId: resourceID,
				Rest:       rest,
			}
			if metricType == sumMetricType {
				series.Labels = map[string]string{
					"metric_type":             metricType,
					"aggregation_temporality": strconv.FormatInt(int64(temporality), 10),
					"is_monotonic":            strconv.FormatBool(monotonic),
				}
			}
			labelGroup(series, req, group, rest)
			labelRegion(series, req, region)
			seriesMap[key] = series
		}
		series.Points = append(series.Points, &observabilityv1.MetricPoint{
			Timestamp: timestamppb.New(bucket),
			Value:     value,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows iteration: %w", err)
	}

	result := make([]*observabilityv1.MetricSeries, 0, len(seriesMap))
	for _, s := range seriesMap {
		result = append(result, s)
	}
	if strings.HasPrefix(req.GetAggregation(), "p") {
		histograms, err := c.queryTrafficMetrics(ctx, req, true)
		if err != nil {
			return nil, err
		}
		result = append(result, histograms...)
	}
	return result, nil
}

func buildMetricsQuery(req *observabilityv1.QueryMetricsRequest, queryTimeout time.Duration) (string, []any) {
	aggFunc := aggregationFunctions[req.GetAggregation()]
	interval := req.GetIntervalSeconds()

	b := &positionalBinder{}
	whereParts := metricsFilters(req, b)
	whereParts = append(whereParts,
		"MetricName = "+b.str(req.GetMetricName()),
		"TimeUnix >= fromUnixTimestamp64Nano("+b.num(req.GetStartTime().AsTime().UnixNano())+")",
		"TimeUnix <= fromUnixTimestamp64Nano("+b.num(req.GetEndTime().AsTime().UnixNano())+")",
		fmt.Sprintf("bitAnd(Flags, %d) = 0", noRecordedValueFlag))

	where := strings.Join(whereParts, " AND ")
	resource := resourceColumn
	if req.GetCombineResources() {
		resource = "''"
	}
	series := resourceColumn + ", " + groupColumn(req) + " AS SeriesGroup, " + metricRegionColumn(req) + " AS Region"
	source := fmt.Sprintf(
		"SELECT %s, TimeUnix, Value, 'gauge' AS MetricType, toInt32(0) AS AggregationTemporality, false AS IsMonotonic "+
			"FROM otel_metrics_gauge WHERE %s UNION ALL "+
			"SELECT %s, TimeUnix, Value, 'sum' AS MetricType, AggregationTemporality, IsMonotonic "+
			"FROM otel_metrics_sum WHERE %s",
		series,
		where,
		series,
		where,
	)
	if req.GetSumPods() {
		return sumPodMetricsQuery(req, queryTimeout)
	}
	// The WHERE clause appears once per table of the UNION.
	args := slices.Concat(b.args, b.args)
	if req.GetTopGroups() > 0 {
		return topGroupsQuery(req, resource, source, queryTimeout), args
	}
	query := fmt.Sprintf(
		"SELECT %s AS GroupResource, SeriesGroup, false AS Rest, Region, "+
			"toStartOfInterval(TimeUnix, INTERVAL %d SECOND) AS bucket, %s(Value) AS agg_value, "+
			"MetricType, AggregationTemporality, IsMonotonic FROM (%s) "+
			"GROUP BY GroupResource, SeriesGroup, Region, bucket, MetricType, AggregationTemporality, IsMonotonic "+
			"ORDER BY GroupResource, SeriesGroup, Region, bucket SETTINGS max_execution_time = %d",
		resource,
		interval,
		aggFunc,
		source,
		int(queryTimeout.Seconds()),
	)
	return query, args
}

// topGroupsQuery aggregates each group's buckets once into states, collects them into one row per
// group, ranks those rows by the group's merged state, and merges every group past top_groups into
// one rest group per bucket.
func topGroupsQuery(
	req *observabilityv1.QueryMetricsRequest,
	resource, source string,
	queryTimeout time.Duration,
) string {
	aggFunc := aggregationFunctions[req.GetAggregation()]
	order := "DESC"
	if req.GetAggregation() == minAggregation {
		order = "ASC"
	}
	return fmt.Sprintf(
		`SELECT Cell.1 AS GroupResource, if(Kept, Members, CAST([], 'Array(String)')) AS SeriesGroup, NOT Kept AS Rest,
 Cell.2 AS Region, Cell.3 AS bucket, %[2]s(Cell.7) AS agg_value, Cell.4 AS MetricType,
 Cell.5 AS AggregationTemporality, Cell.6 AS IsMonotonic
 FROM (SELECT Members, Cells, dense_rank() OVER (ORDER BY GroupTotal %[3]s, Members) <= %[4]d AS Kept
 FROM (SELECT Members, %[2]s(state) AS GroupTotal,
 groupArray((GroupResource, Region, bucket, MetricType, AggregationTemporality, IsMonotonic, state)) AS Cells
 FROM (SELECT %[5]s AS GroupResource, SeriesGroup AS Members, Region,
 toStartOfInterval(TimeUnix, INTERVAL %[6]d SECOND) AS bucket, MetricType, AggregationTemporality, IsMonotonic,
 %[1]s(Value) AS state FROM (%[7]s)
 GROUP BY GroupResource, Members, Region, bucket, MetricType, AggregationTemporality, IsMonotonic)
 GROUP BY Members))
 ARRAY JOIN Cells AS Cell
 GROUP BY GroupResource, SeriesGroup, Rest, Region, bucket, MetricType, AggregationTemporality, IsMonotonic
 ORDER BY GroupResource, SeriesGroup, Rest, Region, bucket SETTINGS max_execution_time = %[8]d`,
		combinator(aggFunc, "State"),
		combinator(aggFunc, "Merge"),
		order,
		req.GetTopGroups(),
		resource,
		req.GetIntervalSeconds(),
		source,
		int(queryTimeout.Seconds()),
	)
}

// combinator applies an aggregate function combinator, keeping a parametric function's parameters:
// quantile(0.5) with State is quantileState(0.5).
func combinator(function, suffix string) string {
	name, parameters, parametric := strings.Cut(function, "(")
	if parametric {
		return name + suffix + "(" + parameters
	}
	return name + suffix
}

// metricsFilters is the scope every metrics query shares, binding every value through b.
func metricsFilters(req *observabilityv1.QueryMetricsRequest, b binder) []string {
	whereParts := []string{workspaceColumn + " = " + b.str(req.GetWorkspaceId())}
	if req.GetEnvironmentId() != "" {
		whereParts = append(whereParts, environmentColumn+" = "+b.str(req.GetEnvironmentId()))
	}
	if req.GetRegion() != "" {
		whereParts = append(whereParts, "ResourceAttributes["+b.str(regionAttribute)+"] = "+b.str(req.GetRegion()))
	}
	if len(req.GetResourceIds()) > 0 {
		whereParts = append(whereParts, resourceIn(req.GetResourceIds(), b))
	}
	if len(req.GetRegions()) > 0 {
		regions := make([]string, 0, len(req.GetRegions()))
		for _, region := range req.GetRegions() {
			regions = append(regions, b.str(region))
		}
		whereParts = append(whereParts, "ResourceAttributes['loco.region'] IN ("+strings.Join(regions, ", ")+")")
	}
	for _, key := range slices.Sorted(maps.Keys(req.GetAttributes())) {
		whereParts = append(whereParts,
			metricAttribute(req.GetWorkspaceId(), key, b)+" = "+b.str(req.GetAttributes()[key]))
	}
	return whereParts
}

// groupKey is a series' group values in a comparable form; no group has more than two.
type groupKey [2]string

func newGroupKey(values []string) groupKey {
	var key groupKey
	copy(key[:], values)
	return key
}

// seriesGroups are the identities that split a resource's series: the pod for by_pod, the
// request's group, or none.
func seriesGroups(req *observabilityv1.QueryMetricsRequest) []seriesGroup {
	if req.GetByPod() {
		return []seriesGroup{podGroup}
	}
	return metricGroups[req.GetGroupBy()]
}

// groupColumn is the array of group values a series belongs to, empty without grouping.
func groupColumn(req *observabilityv1.QueryMetricsRequest) string {
	groups := seriesGroups(req)
	columns := make([]string, 0, len(groups))
	for _, group := range groups {
		columns = append(columns, group.column)
	}
	if len(columns) == 0 {
		return "CAST([], 'Array(String)')"
	}
	return "[" + strings.Join(columns, ", ") + "]"
}

func labelGroup(
	series *observabilityv1.MetricSeries,
	req *observabilityv1.QueryMetricsRequest,
	values []string,
	rest bool,
) {
	groups := seriesGroups(req)
	if len(groups) == 0 || rest {
		return
	}
	if series.Labels == nil {
		series.Labels = map[string]string{}
	}
	for i, group := range groups {
		series.Labels[group.attribute] = values[i]
	}
}

// Each pod counts by the share of the bucket it reported in, measured against the resource's most
// complete pod, so usage neither grows with scrape frequency nor doubles while a rollout overlaps pods.
func sumPodMetricsQuery(req *observabilityv1.QueryMetricsRequest, timeout time.Duration) (string, []any) {
	b := &positionalBinder{}
	filters := metricsFilters(req, b)
	filters = append(filters, "MetricName = "+b.str(req.GetMetricName()),
		"TimeUnix >= fromUnixTimestamp64Nano("+b.num(req.GetStartTime().AsTime().UnixNano())+")",
		"TimeUnix <= fromUnixTimestamp64Nano("+b.num(req.GetEndTime().AsTime().UnixNano())+")",
		fmt.Sprintf("bitAnd(Flags, %d) = 0", noRecordedValueFlag))
	resource := resourceColumn
	if req.GetCombineResources() {
		resource = "''"
	}
	query := fmt.Sprintf(
		`SELECT %s AS GroupResource, CAST([], 'Array(String)') AS SeriesGroup, false AS Rest, Region, bucket,
 sum(usage), 'gauge', toInt32(0), false
 FROM (SELECT ResourceId, Region, bucket, sum(total) / max(samples) AS usage
 FROM (SELECT ResourceId, ResourceAttributes['k8s.pod.uid'] AS uid,
 ResourceAttributes['k8s.pod.name'] AS name, %s AS Region,
 toStartOfInterval(TimeUnix, INTERVAL %d SECOND) AS bucket, sum(Value) AS total, count() AS samples
 FROM otel_metrics_gauge WHERE %s GROUP BY ResourceId, uid, name, Region, bucket)
 GROUP BY ResourceId, Region, bucket)
 GROUP BY GroupResource, Region, bucket ORDER BY GroupResource, Region, bucket SETTINGS max_execution_time = %d`,
		resource,
		metricRegionColumn(req),
		req.GetIntervalSeconds(),
		strings.Join(filters, " AND "),
		int(timeout.Seconds()),
	)
	return query, b.args
}

func metricRegionColumn(req *observabilityv1.QueryMetricsRequest) string {
	if req.GetByRegion() {
		return "ResourceAttributes['loco.region']"
	}
	return "''"
}

func labelRegion(series *observabilityv1.MetricSeries, req *observabilityv1.QueryMetricsRequest, region string) {
	if !req.GetByRegion() {
		return
	}
	if series.Labels == nil {
		series.Labels = map[string]string{}
	}
	series.Labels[regionAttribute] = region
}
