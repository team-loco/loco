package clickhouse

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/internal/bucketmetrics"
	"github.com/team-loco/loco/internal/capacitymetrics"
	"github.com/team-loco/loco/internal/systemtenant"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	regionAttribute     = "loco.region"
	sumMetricType       = "sum"
	minAggregation      = "min"
	rateAggregation     = "rate"
	increaseAggregation = "increase"
	noRecordedValueFlag = 1
)

// aggregationFunctions maps the aggregations the QueryMetricsParams proto rule allows to their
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

// BucketUsageMetrics are the gauges the object store each worker cluster shares reports per bucket,
// under the system tenant, labeled with the bucket's name in BucketAttribute.
var BucketUsageMetrics = []string{bucketmetrics.UsageBytes, bucketmetrics.Objects}

// BucketAttribute is the data point attribute that names a bucket usage gauge's bucket.
const BucketAttribute = bucketmetrics.Attribute

// MetricsQuery is one metrics read: the RPC params, the workspace it reads, and how its series split.
// ByPod comes from workspace requests and GroupBy from installation requests.
type MetricsQuery struct {
	*observabilityv1.QueryMetricsParams
	WorkspaceID   string
	EnvironmentID string
	ResourceIDs   []string
	// ByBucket reads ResourceIDs as the S3 names in BucketAttribute, which BucketUsageMetrics
	// carry under the system tenant in place of a resource ID.
	ByBucket bool
	ByPod    bool
	// Filter narrows the scope above; it never widens it.
	Filter    MetricsFilter
	GroupBy   observabilityv1.MetricGroup
	TopGroups int32
}

func (c *Client) QueryMetrics(
	ctx context.Context,
	req *MetricsQuery,
) ([]*observabilityv1.MetricSeries, error) {
	if agg := req.GetAggregation(); agg == rateAggregation || agg == increaseAggregation {
		return c.queryRate(ctx, req)
	}
	var series, histograms []*observabilityv1.MetricSeries
	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() (err error) {
		series, err = c.queryGaugesAndSums(groupCtx, req)
		return err
	})
	if strings.HasPrefix(req.GetAggregation(), "p") {
		group.Go(func() (err error) {
			histograms, err = c.queryTrafficMetrics(groupCtx, req, histogramBuckets)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	return slices.Concat(series, histograms), nil
}

// queryGaugesAndSums returns the gauge and sum series in the query's row order.
func (c *Client) queryGaugesAndSums(
	ctx context.Context,
	req *MetricsQuery,
) ([]*observabilityv1.MetricSeries, error) {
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
	var result []*observabilityv1.MetricSeries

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
			result = append(result, series)
		}
		series.Points = append(series.Points, &observabilityv1.MetricPoint{
			Timestamp: timestamppb.New(bucket),
			Value:     value,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows iteration: %w", err)
	}

	return result, nil
}

// queryRate rates a counter's samples, or, for a metric without counter samples in range, a
// histogram's observation counts. The histogram query starts alongside and counts only as the fallback.
func (c *Client) queryRate(ctx context.Context, req *MetricsQuery) ([]*observabilityv1.MetricSeries, error) {
	fallbackCtx, cancelFallback := context.WithCancel(ctx)
	defer cancelFallback()
	var counts []*observabilityv1.MetricSeries
	var countsErr error
	var fallback sync.WaitGroup
	fallback.Go(func() {
		counts, countsErr = c.queryTrafficMetrics(fallbackCtx, req, histogramCounts)
	})
	sums, err := c.queryTrafficMetrics(ctx, req, monotonicSums)
	if err != nil || len(sums) > 0 {
		cancelFallback()
	}
	fallback.Wait()
	if err != nil {
		return nil, err
	}
	if len(sums) > 0 {
		return sums, nil
	}
	return counts, countsErr
}

func buildMetricsQuery(req *MetricsQuery, queryTimeout time.Duration) (string, []any) {
	aggFunc := aggregationFunctions[req.GetAggregation()]
	interval := req.GetIntervalSeconds()

	podLimit, isPodLimit := podLimitMetrics[req.GetMetricName()]
	metric := req.GetMetricName()
	if isPodLimit {
		metric = podLimit.usage
	}
	b := &positionalBinder{}
	whereParts := metricsFilters(req, b)
	whereParts = append(
		whereParts,
		metricSamples(metric, req.GetStartTime().AsTime(), req.GetEndTime().AsTime(), b)...)

	where := strings.Join(whereParts, " AND ")
	resource := resourceColumn
	if req.GetCombineResources() {
		resource = "''"
	}
	series := strings.Join([]string{
		seriesResource(req) + " AS " + resourceColumn,
		groupColumn(req) + " AS SeriesGroup",
		metricRegionColumn(req) + " AS Region",
	}, ", ")
	if isPodLimit {
		series += ", ClusterId, ResourceAttributes['k8s.pod.uid'] AS PodUID"
	}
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
	rankingSource, rankingArgs := source, args
	if isPodLimit {
		var limits string
		var limitArgs []any
		if _, reservation := podMetricSources[podLimit.limit]; reservation {
			limits, limitArgs = podRequestsQuery(req, podLimit.limit)
		} else {
			limits, limitArgs = podLimitsQuery(req, podLimit.limit)
		}
		source = fmt.Sprintf(
			"SELECT * REPLACE (%s AS Value) FROM (%s) AS Usage INNER JOIN (%s) AS Limits USING (ClusterId, PodUID)",
			podLimit.value,
			source,
			limits,
		)
		args = append(args, limitArgs...)
	}
	if req.TopGroups > 0 {
		// Pod comparisons all select the same groups from usage, before ceilings can
		// change their ranking or drop pods with no limit. Other metrics keep their own rank.
		podComparison := req.GroupBy == observabilityv1.MetricGroup_METRIC_GROUP_POD &&
			(metric == podCPU.usage || metric == podMemory.usage)
		if isPodLimit && podLimit.value != podLimitColumn {
			podComparison = false
		}
		if !podComparison {
			rankingSource, rankingArgs = source, args
		}
		return topGroupsQuery(req, resource, source, rankingSource, queryTimeout), slices.Concat(rankingArgs, args)
	}
	query := fmt.Sprintf(
		"SELECT %s AS GroupResource, SeriesGroup, false AS Rest, Region, "+
			"toStartOfInterval(TimeUnix, INTERVAL %d SECOND) AS bucket, %s(Value) AS agg_value, "+
			"MetricType, AggregationTemporality, IsMonotonic FROM (%s) "+
			"GROUP BY GroupResource, SeriesGroup, Region, bucket, MetricType, AggregationTemporality, IsMonotonic "+
			"ORDER BY GroupResource, SeriesGroup, Region, MetricType, AggregationTemporality, IsMonotonic, bucket "+
			"SETTINGS max_execution_time = %d",
		resource,
		interval,
		aggFunc,
		source,
		int(queryTimeout.Seconds()),
	)
	return query, args
}

// topGroupsQuery ranks the groups by their aggregate over the range, or by their lowest average for
// min, then aggregates each bucket with every group past top_groups merged into one rest group.
func topGroupsQuery(
	req *MetricsQuery,
	resource, source, rankingSource string,
	queryTimeout time.Duration,
) string {
	aggFunc := aggregationFunctions[req.GetAggregation()]
	rank := aggregationFunctions[req.GetAggregation()] + "(Value) DESC"
	if req.GetAggregation() == minAggregation {
		// A group that stayed low for most of the range outranks one that dipped once.
		rank = "avg(Value) ASC"
	}
	return fmt.Sprintf(
		`SELECT %[1]s AS GroupResource, if(Kept, SeriesGroup, CAST([], 'Array(String)')) AS Grp, NOT Kept AS Rest, Region,
 toStartOfInterval(TimeUnix, INTERVAL %[2]d SECOND) AS bucket, %[3]s(Value) AS agg_value,
 MetricType, AggregationTemporality, IsMonotonic
 FROM (SELECT *, SeriesGroup IN (SELECT SeriesGroup FROM (%[8]s) GROUP BY SeriesGroup
 ORDER BY %[5]s, SeriesGroup LIMIT %[6]d) AS Kept FROM (%[4]s))
 GROUP BY GroupResource, Grp, Rest, Region, bucket, MetricType, AggregationTemporality, IsMonotonic
 ORDER BY GroupResource, Grp, Rest, Region, MetricType, AggregationTemporality, IsMonotonic, bucket
 SETTINGS max_execution_time = %[7]d`,
		resource,
		req.GetIntervalSeconds(),
		aggFunc,
		source,
		rank,
		req.TopGroups,
		int(queryTimeout.Seconds()),
		rankingSource,
	)
}

// podUsage associates a virtual pod ceiling with its usage and source metric.
type podUsage struct{ usage, limit string }

var (
	podCPU    = podUsage{"k8s.pod.cpu.usage", "k8s.container.cpu_limit"}
	podMemory = podUsage{"k8s.pod.memory.working_set", "k8s.container.memory_limit"}
)

const podLimitColumn = "PodLimit"

// podLimitMetrics maps each pod limit metric to its usage and the value it takes from Value and PodLimit.
var podLimitMetrics = map[string]struct {
	podUsage
	value string
}{
	"k8s.pod.cpu.request.current": {podUsage{"k8s.pod.cpu.usage", capacitymetrics.CPU}, podLimitColumn},
	"k8s.pod.memory.request.current": {
		podUsage{"k8s.pod.memory.working_set", capacitymetrics.Memory},
		podLimitColumn,
	},
	"k8s.pod.cpu.limit.current":        {podCPU, podLimitColumn},
	"k8s.pod.memory.limit.current":     {podMemory, podLimitColumn},
	"k8s.pod.cpu.limit.utilization":    {podCPU, "Value / PodLimit"},
	"k8s.pod.memory.limit.utilization": {podMemory, "Value / PodLimit"},
}

// IsPodLimitMetric reports whether the metric is a virtual pod request, limit or limit utilization.
func IsPodLimitMetric(metric string) bool {
	_, ok := podLimitMetrics[metric]
	return ok
}

// limitLookback is the longest collectionInterval the loco-worker chart schema accepts.
const limitLookback = 5 * time.Minute

// podLimitsQuery is each pod's limit: the sum over its containers of the limit metric's latest value.
func podLimitsQuery(req *MetricsQuery, limitMetric string) (string, []any) {
	b := &positionalBinder{}
	start := req.GetStartTime().AsTime().Add(-limitLookback)
	filters := metricsScope(req, b)
	filters = append(
		filters,
		metricSamples(limitMetric, start, req.GetEndTime().AsTime(), b)...)
	return fmt.Sprintf(
		`SELECT ClusterId, PodUID, sum(ContainerLimit) AS PodLimit
 FROM (SELECT ClusterId, ResourceAttributes['k8s.pod.uid'] AS PodUID,
 ResourceAttributes['k8s.container.name'] AS Container,
 argMax(Value, TimeUnix) AS ContainerLimit FROM otel_metrics_gauge WHERE %s GROUP BY ClusterId, PodUID, Container)
 GROUP BY ClusterId, PodUID HAVING PodLimit > 0`,
		strings.Join(filters, " AND "),
	), b.args
}

// Reservation gauges belong to the system tenant and describe the reported pod,
// not the agent that exported them. Usage supplies all user scope and grouping.
func podRequestsQuery(req *MetricsQuery, metric string) (string, []any) {
	b := &positionalBinder{}
	filters := []string{workspaceColumn + " = " + b.str(systemtenant.WorkspaceID)}
	if req.WorkspaceID != systemtenant.WorkspaceID {
		filters = append(filters, "Attributes['workspace_id'] = "+b.str(req.WorkspaceID))
	}
	filters = append(
		filters,
		metricSamples(metric, req.GetStartTime().AsTime().Add(-limitLookback), req.GetEndTime().AsTime(), b)...)
	return fmt.Sprintf(`SELECT ClusterId, %s AS PodUID,
 argMax(Value, TimeUnix) AS PodLimit FROM otel_metrics_gauge WHERE %s
 GROUP BY ClusterId, PodUID`, podMetricSources[metric].identity, strings.Join(filters, " AND ")), b.args
}

// metricSamples selects the recorded samples of one metric in [start, end].
func metricSamples(metric string, start, end time.Time, b binder) []string {
	return append([]string{"MetricName = " + b.str(metric)}, metricTimeRange(start, end, b)...)
}

// metricTimeRange selects the recorded samples in [start, end].
func metricTimeRange(start, end time.Time, b binder) []string {
	return []string{
		"TimeUnix >= fromUnixTimestamp64Nano(" + b.num(start.UnixNano()) + ")",
		"TimeUnix <= fromUnixTimestamp64Nano(" + b.num(end.UnixNano()) + ")",
		fmt.Sprintf("bitAnd(Flags, %d) = 0", noRecordedValueFlag),
	}
}

// metricsFilters is the scope every metrics query shares plus its attribute filters and parsed query,
// binding every value through b.
func metricsFilters(req *MetricsQuery, b binder) []string {
	whereParts := metricsScope(req, b)
	for _, key := range slices.Sorted(maps.Keys(req.GetAttributes())) {
		whereParts = append(whereParts,
			metricAttribute(req.WorkspaceID, req.GetMetricName(), key, b)+" = "+b.str(req.GetAttributes()[key]))
	}
	for _, match := range req.GetAttributeIn() {
		// Positional arguments bind in the order the SQL names them: the key, then its values.
		column := metricAttribute(req.WorkspaceID, req.GetMetricName(), match.GetKey(), b)
		values := make([]string, 0, len(match.GetValues()))
		for _, value := range match.GetValues() {
			values = append(values, b.str(value))
		}
		whereParts = append(whereParts, column+" IN ("+strings.Join(values, ", ")+")")
	}
	if req.Filter.Query != nil {
		whereParts = append(whereParts, metricsFilterSQL(req, b))
	}
	return whereParts
}

// seriesResource is the column that holds a sample's resource: its ID, or a bucket's name.
func seriesResource(req *MetricsQuery) string {
	if req.ByBucket {
		return bucketColumn
	}
	return resourceColumn
}

const bucketColumn = "Attributes['" + BucketAttribute + "']"

// metricsScope selects the request's workspace, environment, regions and resources.
func metricsScope(req *MetricsQuery, b binder) []string {
	whereParts := []string{workspaceColumn + " = " + b.str(req.WorkspaceID)}
	if req.EnvironmentID != "" {
		whereParts = append(whereParts, environmentColumn+" = "+b.str(req.EnvironmentID))
	}
	if req.GetRegion() != "" {
		whereParts = append(whereParts, "ResourceAttributes["+b.str(regionAttribute)+"] = "+b.str(req.GetRegion()))
	}
	if len(req.ResourceIDs) > 0 {
		whereParts = append(whereParts, columnIn(seriesResource(req), req.ResourceIDs, b))
	}
	if len(req.GetRegions()) > 0 {
		regions := make([]string, 0, len(req.GetRegions()))
		for _, region := range req.GetRegions() {
			regions = append(regions, b.str(region))
		}
		whereParts = append(whereParts, "ResourceAttributes['loco.region'] IN ("+strings.Join(regions, ", ")+")")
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
func seriesGroups(req *MetricsQuery) []seriesGroup {
	if req.ByPod {
		return []seriesGroup{podGroup}
	}
	return metricGroups[req.GroupBy]
}

// groupColumn is the array of group values a series belongs to, empty without grouping.
func groupColumn(req *MetricsQuery) string {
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
	req *MetricsQuery,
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

// Reservation points describe the reported pod, not the exporting agent. Exporter
// metadata and source IDs must not split one pod into several contributors.
var podMetricSources = map[string]struct{ identity, nodeAttribute string }{
	capacitymetrics.CPU:    {"Attributes['pod_uid']", capacitymetrics.Node},
	capacitymetrics.Memory: {"Attributes['pod_uid']", capacitymetrics.Node},
}

// Each pod counts by the share of the bucket it reported in, measured against the resource's most
// complete pod, so usage neither grows with scrape frequency nor doubles while a rollout overlaps pods.
func sumPodMetricsQuery(req *MetricsQuery, timeout time.Duration) (string, []any) {
	b := &positionalBinder{}
	filters := metricsFilters(req, b)
	filters = append(
		filters,
		metricSamples(req.GetMetricName(), req.GetStartTime().AsTime(), req.GetEndTime().AsTime(), b)...)
	resource := resourceColumn
	if req.GetCombineResources() {
		resource = "''"
	}
	identity := "tuple(ClusterId, ResourceAttributes['k8s.pod.uid'], Replica, " +
		"ResourceAttributes['k8s.node.name'], ResourceAttributes['k8s.container.name'], mapSort(Attributes))"
	if source, ok := podMetricSources[req.GetMetricName()]; ok {
		identity = "tuple(ClusterId, " + source.identity + ")"
	}
	query := fmt.Sprintf(
		`SELECT %s AS GroupResource, CAST([], 'Array(String)') AS SeriesGroup, false AS Rest, Region, bucket,
 sum(usage), 'gauge', toInt32(0), false
 FROM (SELECT ResourceId, Region, bucket, sum(total) / max(samples) AS usage
 FROM (SELECT ResourceId, %s AS identity, %s AS Region,
 toStartOfInterval(TimeUnix, INTERVAL %d SECOND) AS bucket, sum(Value) AS total, count() AS samples
 FROM otel_metrics_gauge WHERE %s GROUP BY ResourceId, identity, Region, bucket)
 GROUP BY ResourceId, Region, bucket)
 GROUP BY GroupResource, Region, bucket ORDER BY GroupResource, Region, bucket SETTINGS max_execution_time = %d`,
		resource,
		identity,
		metricRegionColumn(req),
		req.GetIntervalSeconds(),
		strings.Join(filters, " AND "),
		int(timeout.Seconds()),
	)
	return query, b.args
}

func metricRegionColumn(req *MetricsQuery) string {
	if req.GetByRegion() {
		return "ResourceAttributes['loco.region']"
	}
	return "''"
}

func labelRegion(series *observabilityv1.MetricSeries, req *MetricsQuery, region string) {
	if !req.GetByRegion() {
		return
	}
	if series.Labels == nil {
		series.Labels = map[string]string{}
	}
	series.Labels[regionAttribute] = region
}
