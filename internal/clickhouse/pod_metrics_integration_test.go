package clickhouse

import (
	"fmt"
	"math"
	"slices"
	"testing"
	"time"
)

const (
	podA            = "web-a"
	podB            = "web-b"
	podUIDAttribute = "k8s.pod.uid"
	cpuLimitMetric  = "k8s.container.cpu_limit"
	appContainer    = "app"
)

type podSample struct {
	workspaceID, resourceID, pod string
	at                           time.Time
	value                        float64
}

// insertPodSamples writes gauge samples, or delta sums covering the minute before each sample.
func (f *queryFixture) insertPodSamples(t *testing.T, metric string, sum bool, samples ...podSample) {
	t.Helper()
	for _, sample := range samples {
		attrs := tenantAttributes(sample.workspaceID, testEnvironmentID, sample.resourceID)
		attrs[regionAttribute], attrs[replicaAttribute], attrs[podUIDAttribute] = testRegion, sample.pod, sample.pod
		query := "INSERT INTO otel_metrics_gauge (ResourceAttributes, MetricName, TimeUnix, Value) VALUES (?, ?, ?, ?)"
		args := []any{attrs, metric, sample.at, sample.value}
		if sum {
			query = "INSERT INTO otel_metrics_sum (ResourceAttributes, MetricName, StartTimeUnix, TimeUnix, Value, " +
				"AggregationTemporality, IsMonotonic) VALUES (?, ?, ?, ?, ?, 1, true)"
			args = []any{attrs, metric, sample.at.Add(-time.Minute), sample.at, sample.value}
		}
		if err := f.conn.Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
}

// podValues queries one bucket per series and keys each value by the series' pod label.
func (f *queryFixture) podValues(t *testing.T, req *MetricsQuery) map[string]float64 {
	t.Helper()
	series, err := f.client.QueryMetrics(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]float64{}
	for _, s := range series {
		if s.GetResourceId() != testResourceID || len(s.GetPoints()) != 1 {
			t.Fatalf("series = %v, want one point for resource %s", s, testResourceID)
		}
		pod, ok := s.GetLabels()[replicaAttribute]
		if !ok {
			t.Fatalf("series %v has no %s label", s, replicaAttribute)
		}
		values[pod] = s.GetPoints()[0].GetValue()
	}
	return values
}

func assertPodValues(t *testing.T, got, want map[string]float64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("pod values = %v, want %v", got, want)
	}
	for pod, value := range want {
		if math.Abs(got[pod]-value) > 1e-9 {
			t.Fatalf("pod values = %v, want %v", got, want)
		}
	}
}

// otherScopes are samples for the same pod names under another resource and another workspace.
func otherScopes(at time.Time) []podSample {
	return []podSample{
		{testWorkspaceID, testWorkerResourceID, podA, at, 100},
		{testWorkspaceID, testWorkerResourceID, "worker-a", at, 100},
		{testOtherWorkspaceID, testResourceID, podA, at, 1000},
		{testOtherWorkspaceID, testResourceID, "web-other", at, 1000},
	}
}

func TestQueryMetricsGroupsGaugesByPod(t *testing.T) {
	f := newQueryFixture(t)
	const metric = "k8s.pod.memory.working_set"
	f.insertPodSamples(t, metric, false,
		podSample{testWorkspaceID, testResourceID, podA, f.start, 0.2},
		podSample{testWorkspaceID, testResourceID, podA, f.start.Add(testSecondGaugeOffset), 0.4},
		podSample{testWorkspaceID, testResourceID, podB, f.start, 0.9},
	)
	f.insertPodSamples(t, metric, false, otherScopes(f.start)...)

	req := metricsRequest(f.start, f.end)
	req.MetricName, req.ByPod = metric, true
	assertPodValues(t, f.podValues(t, req), map[string]float64{podA: 0.3, podB: 0.9})
}

func TestQueryMetricsReturnsSeriesInGroupOrder(t *testing.T) {
	f := newQueryFixture(t)
	const metric = "k8s.pod.memory.working_set"
	pods := make([]string, 8)
	for i := range pods {
		pods[i] = fmt.Sprintf("web-%d", i)
		f.insertPodSamples(t, metric, false, podSample{testWorkspaceID, testResourceID, pods[i], f.start, 1})
	}
	req := metricsRequest(f.start, f.end)
	req.MetricName, req.ByPod = metric, true
	series, err := f.client.QueryMetrics(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(series))
	for _, s := range series {
		got = append(got, s.GetLabels()[replicaAttribute])
	}
	if !slices.Equal(got, pods) {
		t.Fatalf("series order = %v, want %v", got, pods)
	}
}

func TestQueryMetricsGroupsRatesByPod(t *testing.T) {
	f := newQueryFixture(t)
	const metric = "k8s.pod.network.io"
	at := f.start.Add(time.Minute)
	f.insertPodSamples(t, metric, true,
		podSample{testWorkspaceID, testResourceID, podA, at, 60},
		podSample{testWorkspaceID, testResourceID, podB, at, 120},
	)
	f.insertPodSamples(t, metric, true, otherScopes(at)...)

	req := metricsRequest(f.start, at)
	req.MetricName, req.Aggregation, req.ByPod = metric, rateAggregation, true
	assertPodValues(t, f.podValues(t, req), map[string]float64{podA: 1, podB: 2})
}

type containerLimit struct {
	workspaceID, pod, container string
	at                          time.Time
	value                       float64
}

func (f *queryFixture) insertContainerLimits(t *testing.T, limits ...containerLimit) {
	t.Helper()
	for _, limit := range limits {
		attrs := tenantAttributes(limit.workspaceID, testEnvironmentID, testResourceID)
		attrs[regionAttribute], attrs[replicaAttribute], attrs[podUIDAttribute] = testRegion, limit.pod, limit.pod
		attrs["k8s.container.name"] = limit.container
		if err := f.conn.Exec(t.Context(),
			"INSERT INTO otel_metrics_gauge (ResourceAttributes, MetricName, TimeUnix, Value) VALUES (?, ?, ?, ?)",
			attrs, cpuLimitMetric, limit.at, limit.value,
		); err != nil {
			t.Fatal(err)
		}
	}
}

func TestQueryMetricsDividesUsageByThePodLimit(t *testing.T) {
	f := newQueryFixture(t)
	later := f.start.Add(testSecondGaugeOffset)
	f.insertPodSamples(t, testMetricName, false,
		podSample{testWorkspaceID, testResourceID, podA, f.start, 0.2},
		podSample{testWorkspaceID, testResourceID, podA, later, 0.4},
		podSample{testWorkspaceID, testResourceID, podB, f.start, 0.9},
		podSample{testWorkspaceID, testResourceID, "web-unlimited", f.start, 0.5},
	)
	f.insertPodSamples(t, testMetricName, false, otherScopes(f.start)...)
	f.insertContainerLimits(t,
		containerLimit{testWorkspaceID, podA, appContainer, f.start, 0.25},
		containerLimit{testWorkspaceID, podA, "sidecar", f.start.Add(-limitLookback / 2), 0.75},
		containerLimit{testWorkspaceID, podB, appContainer, f.start, 1},
		containerLimit{testWorkspaceID, podB, appContainer, later, 2},
		containerLimit{testOtherWorkspaceID, podA, appContainer, f.start, 1000},
	)

	req := metricsRequest(f.start, f.end)
	req.MetricName, req.ByPod = "k8s.pod.cpu.limit.utilization", true
	assertPodValues(t, f.podValues(t, req), map[string]float64{podA: 0.3, podB: 0.45})

	req.ByPod, req.Aggregation = false, maxAggregation
	series, err := f.client.QueryMetrics(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(series) != 1 || len(series[0].GetPoints()) != 1 || series[0].GetPoints()[0].GetValue() != 0.45 {
		t.Fatalf("series = %v, want one point of 0.45, the highest share of any pod", series)
	}
}

func TestSummedContainerRequestsPreserveAllContainersAndNodes(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start.Truncate(time.Minute)
	for _, item := range []struct {
		node, container string
		value           float64
	}{
		{"a", "frontend", 0.25}, {"a", "helper", 0.1}, {"b", "frontend", 0.5},
	} {
		attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
		attrs[regionAttribute] = testRegion
		attrs["k8s.node.name"] = item.node
		attrs["k8s.pod.uid"] = "pod-" + item.node
		attrs["k8s.container.name"] = item.container
		for _, at := range []time.Time{start, start.Add(10 * time.Second)} {
			if err := f.conn.Exec(
				t.Context(),
				"INSERT INTO otel_metrics_gauge (ResourceAttributes,MetricName,TimeUnix,Value) VALUES (?,?,?,?)",
				attrs,
				"k8s.container.cpu_request",
				at,
				item.value,
			); err != nil {
				t.Fatal(err)
			}
		}
	}
	req := metricsRequest(start, start.Add(time.Minute))
	req.MetricName = "k8s.container.cpu_request"
	req.SumPods = true
	req.Aggregation = avgAggregation
	req.IntervalSeconds = 60
	series, err := f.client.QueryMetrics(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(series) != 1 || len(series[0].GetPoints()) != 1 {
		t.Fatalf("summed requests=%v", series)
	}
	if got := series[0].GetPoints()[0].GetValue(); math.Abs(got-0.85) > 1e-9 {
		t.Fatalf("request=%g, want 0.85", got)
	}
}
