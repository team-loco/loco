package ingest

import (
	"context"
	"iter"
	"maps"
	"slices"
	"strconv"
	"strings"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	ingestv1 "github.com/team-loco/loco/gen/go/loco/ingest/v1"
	"github.com/team-loco/loco/internal/systemtenant"
)

const (
	organizationAttribute  = "loco.organization.id"
	workspaceAttribute     = systemtenant.WorkspaceAttribute
	environmentAttribute   = "loco.environment.id"
	resourceAttribute      = "loco.resource.id"
	clusterAttribute       = "loco.cluster.id"
	retentionAttribute     = "loco.retention.days"
	rejectionMessagePrefix = "rejected records: "
	rejectionSeparator     = ", "
	rejectionCountSep      = "="
)

// rejectFunc reports whether to drop a resource's record at timestamp.
type rejectFunc func(resource pcommon.Resource, timestamp pcommon.Timestamp) bool

type tenancyFilter struct {
	ctx       context.Context
	admission *Admission
	counts    map[verdict]int64
	err       error
	workload  bool
	// retention holds the retention of each workspace whose records passed admission.
	retention map[string]*ingestv1.Retention
}

func newTenancyFilter(ctx context.Context, admission *Admission) *tenancyFilter {
	return &tenancyFilter{ctx: ctx, admission: admission, counts: map[verdict]int64{}}
}

func (f *tenancyFilter) reject(resource pcommon.Resource, timestamp pcommon.Timestamp) bool {
	if f.err != nil || f.admission.system(resource) {
		return false
	}
	if platformScope(resource) {
		f.counts[rejectPlatformTenant]++
		return true
	}
	result, err := f.admission.check(f.ctx, workspaceOf(resource), resourceOf(resource), timestamp.AsTime())
	if err != nil {
		f.err = err
		return false
	}
	if result == accepted {
		return false
	}
	f.counts[result]++
	return true
}

// unretained rejects a workload record whose retention is unknown, which ClickHouse cannot store.
func (f *tenancyFilter) unretained(resource pcommon.Resource, _ pcommon.Timestamp) bool {
	if f.err != nil || f.admission.system(resource) || f.days(resource) != nil {
		return false
	}
	f.counts[rejectNoRetention]++
	return true
}

// lookupRetention loads the retention of each workspace the resources name that the snapshot places.
func (f *tenancyFilter) lookupRetention(resources []pcommon.Resource) {
	if f.err != nil {
		return
	}
	var placed []string
	for _, resource := range resources {
		if f.admission.system(resource) {
			continue
		}
		if workspace := workspaceOf(resource); workspace != "" && f.admission.placed(workspace) {
			placed = append(placed, workspace)
		}
	}
	gate := f.admission.gate
	f.retention, f.err = gate.retention.lookup(f.ctx, placed, gate.fetchRetention(f.admission.token))
}

// days is how long to keep a workload resource's records: its workspace's retention, or the
// cluster's for a resource outside every workspace.
func (f *tenancyFilter) days(resource pcommon.Resource) *ingestv1.Retention {
	if workspace := workspaceOf(resource); workspace != "" {
		return f.retention[workspace]
	}
	return f.admission.placements.retention
}

func (f *tenancyFilter) rejected() int64 {
	var total int64
	for _, count := range f.counts {
		total += count
	}
	return total
}

func (f *tenancyFilter) message() string {
	reasons := slices.Sorted(maps.Keys(f.counts))
	parts := make([]string, 0, len(reasons))
	for _, reason := range reasons {
		count := strconv.FormatInt(f.counts[reason], 10)
		parts = append(parts, string(reason)+rejectionCountSep+count)
	}
	return rejectionMessagePrefix + strings.Join(parts, rejectionSeparator)
}

// stamp sets the cluster and the days to keep each resource's records of one signal, replacing
// any values the client sent, and moves system records into the system tenant.
func (f *tenancyFilter) stamp(resources []pcommon.Resource, signalDays func(*ingestv1.Retention) int32) {
	if f.err != nil {
		return
	}
	for _, resource := range resources {
		attrs := resource.Attributes()
		attrs.PutStr(clusterAttribute, f.admission.ClusterID)
		if f.admission.system(resource) {
			stampSystem(attrs)
			attrs.PutStr(retentionAttribute, strconv.Itoa(int(f.admission.gate.cfg.SystemRetentionDays)))
			continue
		}
		f.workload = true
		attrs.PutStr(retentionAttribute, strconv.Itoa(int(signalDays(f.days(resource)))))
	}
}

func stampSystem(attrs pcommon.Map) {
	for _, key := range []string{organizationAttribute, environmentAttribute, resourceAttribute} {
		attrs.Remove(key)
	}
	attrs.PutStr(workspaceAttribute, systemtenant.WorkspaceID)
	attrs.PutStr(systemtenant.ScopeAttribute, systemtenant.PlatformScope)
}

func platformScope(resource pcommon.Resource) bool {
	value, _ := resource.Attributes().Get(systemtenant.ScopeAttribute)
	return value.Str() == systemtenant.PlatformScope
}

func workspaceOf(resource pcommon.Resource) string {
	value, _ := resource.Attributes().Get(workspaceAttribute)
	return value.Str()
}

func resourceOf(resource pcommon.Resource) string {
	value, _ := resource.Attributes().Get(resourceAttribute)
	return value.Str()
}

// resourceSlice is one signal's records grouped by resource, such as plog.ResourceLogsSlice.
type resourceSlice[E interface{ Resource() pcommon.Resource }] interface {
	RemoveIf(func(E) bool)
	All() iter.Seq2[int, E]
}

// admit drops the records f rejects and then those whose retention is unknown, removing each
// resource emptied drops every record of, and returns the resources left.
func admit[E interface{ Resource() pcommon.Resource }](
	f *tenancyFilter, all resourceSlice[E], emptied func(E, rejectFunc) bool,
) []pcommon.Resource {
	all.RemoveIf(func(element E) bool { return emptied(element, f.reject) })
	f.lookupRetention(resourcesOf(all))
	all.RemoveIf(func(element E) bool { return emptied(element, f.unretained) })
	return resourcesOf(all)
}

func resourcesOf[E interface{ Resource() pcommon.Resource }](all resourceSlice[E]) []pcommon.Resource {
	var resources []pcommon.Resource
	for _, element := range all.All() {
		resources = append(resources, element.Resource())
	}
	return resources
}

func (f *tenancyFilter) logs(logs plog.Logs) {
	f.stampWithoutCluster(admit(f, logs.ResourceLogs(), logsEmptied), (*ingestv1.Retention).GetLogDays)
}

func logsEmptied(resourceLogs plog.ResourceLogs, reject rejectFunc) bool {
	resource := resourceLogs.Resource()
	resourceLogs.ScopeLogs().RemoveIf(func(scopeLogs plog.ScopeLogs) bool {
		scopeLogs.LogRecords().RemoveIf(func(record plog.LogRecord) bool {
			timestamp := record.Timestamp()
			if timestamp == 0 {
				timestamp = record.ObservedTimestamp()
			}
			return reject(resource, timestamp)
		})
		return scopeLogs.LogRecords().Len() == 0
	})
	return resourceLogs.ScopeLogs().Len() == 0
}

// stampWithoutCluster stamps resources and then removes the cluster from a workspace's, which
// nothing reads on its logs and spans.
func (f *tenancyFilter) stampWithoutCluster(resources []pcommon.Resource, signalDays func(*ingestv1.Retention) int32) {
	var workspaces []pcommon.Resource
	for _, resource := range resources {
		if workspaceOf(resource) != "" && !f.admission.system(resource) {
			workspaces = append(workspaces, resource)
		}
	}
	f.stamp(resources, signalDays)
	for _, resource := range workspaces {
		resource.Attributes().Remove(clusterAttribute)
	}
}

func (f *tenancyFilter) traces(traces ptrace.Traces) {
	f.stampWithoutCluster(admit(f, traces.ResourceSpans(), spansEmptied), (*ingestv1.Retention).GetTraceDays)
}

func spansEmptied(resourceSpans ptrace.ResourceSpans, reject rejectFunc) bool {
	resource := resourceSpans.Resource()
	resourceSpans.ScopeSpans().RemoveIf(func(scopeSpans ptrace.ScopeSpans) bool {
		scopeSpans.Spans().RemoveIf(func(span ptrace.Span) bool {
			return reject(resource, span.StartTimestamp())
		})
		return scopeSpans.Spans().Len() == 0
	})
	return resourceSpans.ScopeSpans().Len() == 0
}

func (f *tenancyFilter) metrics(metrics pmetric.Metrics) {
	f.rejectSummaries(metrics)
	f.stamp(admit(f, metrics.ResourceMetrics(), metricsEmptied), (*ingestv1.Retention).GetMetricDays)
}

// rejectSummaries drops summary metrics, which ClickHouse has no table for.
func (f *tenancyFilter) rejectSummaries(metrics pmetric.Metrics) {
	for _, resourceMetrics := range metrics.ResourceMetrics().All() {
		for _, scopeMetrics := range resourceMetrics.ScopeMetrics().All() {
			scopeMetrics.Metrics().RemoveIf(func(metric pmetric.Metric) bool {
				if metric.Type() != pmetric.MetricTypeSummary {
					return false
				}
				f.counts[rejectSummary] += int64(metric.Summary().DataPoints().Len())
				return true
			})
		}
	}
}

func metricsEmptied(resourceMetrics pmetric.ResourceMetrics, reject rejectFunc) bool {
	resource := resourceMetrics.Resource()
	resourceMetrics.ScopeMetrics().RemoveIf(func(scopeMetrics pmetric.ScopeMetrics) bool {
		scopeMetrics.Metrics().RemoveIf(func(metric pmetric.Metric) bool {
			return metricEmptied(resource, metric, reject)
		})
		return scopeMetrics.Metrics().Len() == 0
	})
	return resourceMetrics.ScopeMetrics().Len() == 0
}

func metricEmptied(resource pcommon.Resource, metric pmetric.Metric, reject rejectFunc) bool {
	switch metric.Type() {
	case pmetric.MetricTypeGauge:
		points := metric.Gauge().DataPoints()
		points.RemoveIf(func(point pmetric.NumberDataPoint) bool { return reject(resource, point.Timestamp()) })
		return points.Len() == 0
	case pmetric.MetricTypeSum:
		points := metric.Sum().DataPoints()
		points.RemoveIf(func(point pmetric.NumberDataPoint) bool { return reject(resource, point.Timestamp()) })
		return points.Len() == 0
	case pmetric.MetricTypeHistogram:
		points := metric.Histogram().DataPoints()
		points.RemoveIf(func(point pmetric.HistogramDataPoint) bool { return reject(resource, point.Timestamp()) })
		return points.Len() == 0
	case pmetric.MetricTypeExponentialHistogram:
		points := metric.ExponentialHistogram().DataPoints()
		points.RemoveIf(func(point pmetric.ExponentialHistogramDataPoint) bool {
			return reject(resource, point.Timestamp())
		})
		return points.Len() == 0
	case pmetric.MetricTypeEmpty, pmetric.MetricTypeSummary:
		return false
	default:
		return false
	}
}
