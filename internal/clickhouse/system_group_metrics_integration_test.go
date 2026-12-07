package clickhouse

import (
	"cmp"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/internal/capacitymetrics"
	"github.com/team-loco/loco/internal/systemtenant"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	restGroup = "rest"
	clusterA  = "cluster-a"
	clusterB  = "cluster-b"
	clusterC  = "cluster-c"
	clusterD  = "cluster-d"
	podC      = "web-c"
	podD      = "pod-d"
	nodeA     = "node-a"
	nodeB     = "node-b"
	// apiComponent is the API's service.name.
	apiComponent = "loco-api"
)

type systemSample struct {
	cluster, pod string
	at           time.Time
	value        float64
	// node and component default to nodeA and loco-controller.
	node, component string
	container       string
	// counts makes the sample a delta histogram with bounds 0.1 and 1.
	counts []uint64
}

// insertSystemSamples writes system-tenant gauges, or delta sums or histograms covering the minute
// before each sample, with a copy under a workspace that installation queries must not read.
func (f *queryFixture) insertSystemSamples(t *testing.T, metric string, sum bool, samples ...systemSample) {
	t.Helper()
	for _, sample := range samples {
		for _, workspaceID := range []string{systemtenant.WorkspaceID, testWorkspaceID} {
			component := cmp.Or(sample.component, "loco-controller")
			attrs := map[string]string{
				workspaceAttributeKey: workspaceID,
				componentAttribute:    component,
				clusterAttribute:      sample.cluster,
				podAttribute:          sample.pod,
				podUIDAttribute:       sample.pod,
				"k8s.container.name":  sample.container,
				nodeAttribute:         cmp.Or(sample.node, nodeA),
				retentionAttributeKey: strconv.Itoa(testRetentionDays),
			}
			value := sample.value
			if workspaceID != systemtenant.WorkspaceID {
				value = 1000
			}
			query := "INSERT INTO otel_metrics_gauge (ResourceAttributes, ServiceName, MetricName, TimeUnix, Value) " +
				"VALUES (?, ?, ?, ?, ?)"
			args := []any{attrs, component, metric, sample.at, value}
			if sum {
				query = "INSERT INTO otel_metrics_sum (ResourceAttributes, ServiceName, MetricName, StartTimeUnix, " +
					"TimeUnix, Value, AggregationTemporality, IsMonotonic) VALUES (?, ?, ?, ?, ?, ?, 1, true)"
				args = []any{attrs, component, metric, sample.at.Add(-time.Minute), sample.at, value}
			}
			if sample.counts != nil {
				counts := sample.counts
				if workspaceID != systemtenant.WorkspaceID {
					counts = []uint64{0, 0, 1000}
				}
				var total uint64
				for _, count := range counts {
					total += count
				}
				query = "INSERT INTO otel_metrics_histogram (ResourceAttributes, ServiceName, MetricName, StartTimeUnix, " +
					"TimeUnix, BucketCounts, ExplicitBounds, Count, AggregationTemporality) VALUES (?, ?, ?, ?, ?, ?, [0.1, 1], ?, 1)"
				args = []any{attrs, component, metric, sample.at.Add(-time.Minute), sample.at, counts, total}
			}
			if err := f.conn.Exec(t.Context(), query, args...); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// singleBucket is a range of testDataAge aligned to its own length, so every sample in it falls in one
// bucket of that interval.
func (f *queryFixture) singleBucket() (time.Time, time.Time) {
	start := f.start.Truncate(testDataAge)
	return start, start.Add(testDataAge)
}

// groupValues queries one bucket per series and keys each value by its group labels joined with
// a slash, or rest.
func (f *queryFixture) groupValues(
	t *testing.T,
	metric, aggregation string,
	group observabilityv1.MetricGroup,
	top int32,
	start, end time.Time,
) map[string]float64 {
	t.Helper()
	series, err := f.client.QueryMetrics(
		t.Context(),
		&MetricsQuery{
			QueryMetricsParams: &observabilityv1.QueryMetricsParams{
				StartTime:       timestamppb.New(start),
				EndTime:         timestamppb.New(end),
				MetricName:      metric,
				IntervalSeconds: int32(end.Sub(start).Seconds()),
				Aggregation:     aggregation,
			},
			WorkspaceID: systemtenant.WorkspaceID,
			GroupBy:     group,
			TopGroups:   top,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]float64{}
	for _, s := range series {
		if len(s.GetPoints()) != 1 {
			t.Fatalf("series = %v, want one point", s)
		}
		labels := []string{}
		for _, group := range metricGroups[group] {
			if label, ok := s.GetLabels()[group.attribute]; ok {
				labels = append(labels, label)
			}
		}
		if s.GetRest() != (len(labels) == 0) {
			t.Fatalf("series %v: rest = %v with group labels %v", s, s.GetRest(), labels)
		}
		name := strings.Join(labels, "/")
		if s.GetRest() {
			name = restGroup
		}
		if _, seen := values[name]; seen {
			t.Fatalf("series %q returned twice in %v", name, series)
		}
		values[name] = s.GetPoints()[0].GetValue()
	}
	return values
}

func TestInstallationGaugesSplitByCluster(t *testing.T) {
	f := newQueryFixture(t)
	start, end := f.singleBucket()
	const metric = "k8s.node.cpu.usage"
	f.insertSystemSamples(t, metric, false,
		systemSample{cluster: clusterA, pod: podA, at: start, value: 1},
		systemSample{cluster: clusterA, pod: podA, at: start.Add(time.Minute), value: 3},
		systemSample{cluster: clusterB, pod: podB, at: start, value: 5},
		systemSample{cluster: systemtenant.ControlPlaneClusterID, pod: "pod-api", at: start, value: 7},
	)
	cluster := observabilityv1.MetricGroup_METRIC_GROUP_CLUSTER
	assertPodValues(t, f.groupValues(t, metric, avgAggregation, cluster, 0, start, end),
		map[string]float64{clusterA: 2, clusterB: 5, systemtenant.ControlPlaneClusterID: 7})
	assertPodValues(t, f.groupValues(t, metric, maxAggregation, cluster, 0, start, end),
		map[string]float64{clusterA: 3, clusterB: 5, systemtenant.ControlPlaneClusterID: 7})
}

func TestInstallationGaugesSplitByNodeWithinEachCluster(t *testing.T) {
	f := newQueryFixture(t)
	start, end := f.singleBucket()
	const metric = "k8s.node.cpu.usage"
	f.insertSystemSamples(t, metric, false,
		systemSample{cluster: clusterA, pod: podA, at: start, value: 1},
		systemSample{cluster: clusterA, pod: podA, at: start, value: 2, node: nodeB},
		systemSample{cluster: clusterB, pod: podB, at: start, value: 5},
	)
	assertPodValues(t,
		f.groupValues(t, metric, maxAggregation, observabilityv1.MetricGroup_METRIC_GROUP_NODE, 0, start, end),
		map[string]float64{clusterA + "/" + nodeA: 1, clusterA + "/" + nodeB: 2, clusterB + "/" + nodeA: 5})
}

func TestInstallationGaugesSplitByComponent(t *testing.T) {
	f := newQueryFixture(t)
	start, end := f.singleBucket()
	const metric = "go.goroutine.count"
	f.insertSystemSamples(
		t,
		metric,
		false,
		systemSample{cluster: clusterA, pod: podA, at: start, value: 30},
		systemSample{
			cluster:   systemtenant.ControlPlaneClusterID,
			pod:       podB,
			at:        start,
			value:     90,
			component: apiComponent,
		},
	)
	assertPodValues(t,
		f.groupValues(t, metric, maxAggregation, observabilityv1.MetricGroup_METRIC_GROUP_COMPONENT, 0, start, end),
		map[string]float64{"loco-controller": 30, apiComponent: 90})
}

func TestInstallationGaugesSplitByPod(t *testing.T) {
	f := newQueryFixture(t)
	start, end := f.singleBucket()
	const metric = "workqueue_depth"
	f.insertSystemSamples(t, metric, false,
		systemSample{cluster: clusterA, pod: "leader", at: start, value: 4},
		systemSample{cluster: clusterA, pod: "standby", at: start, value: 0},
		systemSample{cluster: clusterB, pod: "leader", at: start, value: 9},
	)
	assertPodValues(t,
		f.groupValues(t, metric, maxAggregation, observabilityv1.MetricGroup_METRIC_GROUP_POD, 0, start, end),
		map[string]float64{clusterA + "/leader": 4, clusterA + "/standby": 0, clusterB + "/leader": 9})
}

func TestInstallationPodLimitsSumEachPodsContainers(t *testing.T) {
	const proxyContainer, gatewayContainer = "proxy", "gateway"
	f := newQueryFixture(t)
	start, end := f.singleBucket()
	f.insertSystemSamples(t, "k8s.pod.memory.working_set", false,
		systemSample{cluster: clusterA, pod: podA, at: start, value: 100},
		systemSample{cluster: clusterA, pod: podB, at: start, value: 50},
		systemSample{cluster: clusterB, pod: podC, at: start, value: 10},
	)
	f.insertSystemSamples(t, "k8s.pod.cpu.usage", false,
		systemSample{cluster: clusterA, pod: podA, at: start, value: 0.1},
		systemSample{cluster: clusterB, pod: podC, at: start, value: 0.1},
	)
	f.insertSystemSamples(t, "k8s.container.cpu_limit", false,
		systemSample{cluster: clusterA, pod: podA, container: proxyContainer, at: start, value: 0.5},
		systemSample{cluster: clusterA, pod: podA, container: gatewayContainer, at: start, value: 0.25},
		systemSample{cluster: clusterB, pod: podC, container: proxyContainer, at: start, value: 1},
	)
	f.insertSystemSamples(t, "k8s.container.memory_limit", false,
		systemSample{cluster: clusterA, pod: podA, container: proxyContainer, at: start, value: 300},
		systemSample{cluster: clusterA, pod: podA, container: gatewayContainer, at: start, value: 200},
		systemSample{cluster: clusterA, pod: podB, container: proxyContainer, at: start, value: 400},
		systemSample{cluster: clusterB, pod: podC, container: proxyContainer, at: start, value: 300},
		systemSample{cluster: clusterB, pod: podC, container: gatewayContainer, at: start, value: 300},
	)
	cluster := observabilityv1.MetricGroup_METRIC_GROUP_CLUSTER
	assertPodValues(t,
		f.groupValues(t, "k8s.pod.memory.limit.current", maxAggregation, cluster, 7, start, end),
		map[string]float64{clusterA: 500, clusterB: 600})
	assertPodValues(t,
		f.groupValues(t, "k8s.pod.cpu.limit.current", maxAggregation, cluster, 7, start, end),
		map[string]float64{clusterA: 0.75, clusterB: 1})
}

func TestInstallationGaugesKeepTopGroupsAndFoldTheRest(t *testing.T) {
	f := newQueryFixture(t)
	start, end := f.singleBucket()
	const metric = "k8s.node.cpu.usage"
	f.insertSystemSamples(t, metric, false,
		systemSample{cluster: clusterA, pod: podA, at: start, value: 1},
		systemSample{cluster: clusterB, pod: podB, at: start, value: 3},
		systemSample{cluster: clusterB, pod: podB, at: start.Add(time.Minute), value: 3},
		systemSample{cluster: clusterC, pod: podC, at: start, value: 6},
		systemSample{cluster: clusterD, pod: podD, at: start, value: 2},
		systemSample{cluster: clusterD, pod: podD, at: start.Add(time.Minute), value: 10},
	)
	cluster := observabilityv1.MetricGroup_METRIC_GROUP_CLUSTER
	// Ranked by the aggregate over the range: avg d=6, c=6, b=3, a=1; max d=10, c=6, b=3, a=1.
	assertPodValues(t, f.groupValues(t, metric, avgAggregation, cluster, 2, start, end),
		map[string]float64{clusterC: 6, clusterD: 6, restGroup: (1.0 + 3 + 3) / 3})
	assertPodValues(t, f.groupValues(t, metric, maxAggregation, cluster, 1, start, end),
		map[string]float64{clusterD: 10, restGroup: 6})
	assertPodValues(t, f.groupValues(t, metric, maxAggregation, cluster, 4, start, end),
		map[string]float64{clusterA: 1, clusterB: 3, clusterC: 6, clusterD: 10})
	// min keeps the lowest averages, a=1 and b=3, and draws each bucket's minimum.
	assertPodValues(t, f.groupValues(t, metric, "min", cluster, 2, start, end),
		map[string]float64{clusterA: 1, clusterB: 3, restGroup: 2})
	// Gauge percentiles fold the rest over its raw values: the median of 1, 3, 3, 2 and 10.
	assertPodValues(t, f.groupValues(t, metric, medianAggregation, cluster, 1, start, end),
		map[string]float64{clusterC: 6, restGroup: 3})
}

func TestInstallationRatesKeepTopGroupsAndSumTheRest(t *testing.T) {
	f := newQueryFixture(t)
	const metric = "controller_runtime_reconcile_total"
	at := f.start.Add(time.Minute)
	f.insertSystemSamples(t, metric, true,
		systemSample{cluster: clusterA, pod: podA, at: at, value: 60},
		systemSample{cluster: clusterB, pod: podB, at: at, value: 120},
		systemSample{cluster: clusterC, pod: podC, at: at, value: 600},
		systemSample{cluster: clusterC, pod: "pod-c2", at: at, value: 60},
	)
	cluster := observabilityv1.MetricGroup_METRIC_GROUP_CLUSTER
	assertPodValues(t, f.groupValues(t, metric, rateAggregation, cluster, 0, f.start, at),
		map[string]float64{clusterA: 1, clusterB: 2, clusterC: 11})
	assertPodValues(t, f.groupValues(t, metric, rateAggregation, cluster, 1, f.start, at),
		map[string]float64{clusterC: 11, restGroup: 3})
	assertPodValues(t,
		f.groupValues(t, metric, rateAggregation, observabilityv1.MetricGroup_METRIC_GROUP_POD, 2, f.start, at),
		map[string]float64{clusterC + "/" + podC: 10, clusterB + "/" + podB: 2, restGroup: 2})
}

func TestOnlyControlPlaneRowsSplitByTheClusterTheirDataPointsName(t *testing.T) {
	f := newQueryFixture(t)
	const metric = "loco.ingest.records"
	rows := []struct {
		resourceCluster, pointCluster string
		value                         float64
	}{
		{systemtenant.ControlPlaneClusterID, clusterA, 4},
		{systemtenant.ControlPlaneClusterID, clusterB, 90},
		{systemtenant.ControlPlaneClusterID, "unauthenticated", 2},
		// A worker cluster cannot place its rows under another cluster.
		{clusterC, clusterA, 1000},
	}
	query := "INSERT INTO otel_metrics_gauge (ResourceAttributes, Attributes, MetricName, TimeUnix, Value) " +
		"VALUES (?, ?, ?, ?, ?)"
	for _, row := range rows {
		resource := map[string]string{
			workspaceAttributeKey: systemtenant.WorkspaceID,
			componentAttribute:    "loco-obs-proxy",
			clusterAttribute:      row.resourceCluster,
			retentionAttributeKey: strconv.Itoa(testRetentionDays),
		}
		point := map[string]string{clusterAttribute: row.pointCluster}
		if err := f.conn.Exec(t.Context(), query, resource, point, metric, f.start, row.value); err != nil {
			t.Fatal(err)
		}
	}
	cluster := observabilityv1.MetricGroup_METRIC_GROUP_CLUSTER
	assertPodValues(t, f.groupValues(t, metric, maxAggregation, cluster, 0, f.start, f.end),
		map[string]float64{clusterA: 4, clusterB: 90, clusterC: 1000, "unauthenticated": 2})
	series, err := f.client.QueryMetrics(
		t.Context(),
		&MetricsQuery{
			QueryMetricsParams: &observabilityv1.QueryMetricsParams{
				StartTime:       timestamppb.New(f.start),
				EndTime:         timestamppb.New(f.end),
				MetricName:      metric,
				IntervalSeconds: int32(f.end.Sub(f.start).Seconds()),
				Aggregation:     maxAggregation,
				Attributes:      map[string]string{"cluster": clusterA},
			},
			WorkspaceID: systemtenant.WorkspaceID,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(series) != 1 || len(series[0].GetPoints()) != 1 || series[0].GetPoints()[0].GetValue() != 4 {
		t.Fatalf("@cluster:%s series = %v, want only the control plane's point that names it", clusterA, series)
	}
}

// TestInstallationMinimumKeepsTheLongestDisconnectedCluster ranks the agents' stream-connected gauge
// by its average, so a cluster disconnected for most of the range keeps its line among more clusters
// than fit that each dropped to 0 once.
func TestInstallationMinimumKeepsTheLongestDisconnectedCluster(t *testing.T) {
	f := newQueryFixture(t)
	start, end := f.singleBucket()
	const (
		metric       = "loco.agent.sync.connected"
		blipped      = 10
		samples      = 10
		top          = 7
		disconnected = "cluster-disconnected"
	)
	inserted := make([]systemSample, 0, (1+blipped)*samples)
	for minute := range samples {
		at := start.Add(time.Duration(minute) * time.Minute)
		inserted = append(
			inserted,
			systemSample{cluster: disconnected, pod: podA, at: at, value: float64(min(minute/9, 1))},
		)
		for i := range blipped {
			value := 1.0
			if minute == i%samples {
				value = 0
			}
			inserted = append(
				inserted,
				systemSample{cluster: "cluster-blipped-" + strconv.Itoa(i), pod: podA, at: at, value: value},
			)
		}
	}
	f.insertSystemSamples(t, metric, false, inserted...)
	got := f.groupValues(t, metric, minAggregation, observabilityv1.MetricGroup_METRIC_GROUP_CLUSTER, top, start, end)
	if value, kept := got[disconnected]; !kept || value != 0 {
		t.Fatalf("groups = %v, want %s drawn at 0", got, disconnected)
	}
	if len(got) != top+1 {
		t.Fatalf("groups = %v, want %d kept groups and the rest", got, top)
	}
}

func TestInstallationHistogramsSplitByGroupAndKeepTopGroups(t *testing.T) {
	f := newQueryFixture(t)
	const metric = "rpc.server.call.duration"
	at := f.start.Add(time.Minute)
	f.insertSystemSamples(t, metric, false,
		systemSample{cluster: clusterA, pod: podA, at: at, counts: []uint64{30, 0, 1}},
		systemSample{cluster: clusterA, pod: "web-x", at: at, counts: []uint64{20, 0, 0}},
		systemSample{cluster: clusterB, pod: podB, at: at, counts: []uint64{0, 0, 10}},
		systemSample{cluster: clusterC, pod: podC, at: at, counts: []uint64{2, 2, 0}},
	)
	cluster, pod := observabilityv1.MetricGroup_METRIC_GROUP_CLUSTER, observabilityv1.MetricGroup_METRIC_GROUP_POD
	// a's median interpolates inside its first bucket, b's lies past the last bound, c's ends its first bucket.
	assertPodValues(t, f.groupValues(t, metric, medianAggregation, cluster, 0, f.start, at),
		map[string]float64{clusterA: 0.1 * 25.5 / 50, clusterB: 1, clusterC: 0.1})
	assertPodValues(t, f.groupValues(t, metric, "p99", cluster, 0, f.start, at),
		map[string]float64{clusterA: 1, clusterB: 1, clusterC: 0.1 + 0.9*(3.96-2)/2})
	// Percentiles rank by observations and fold no rest: a has 51, b 10 and c 4, though b has most past the last bound.
	assertPodValues(t, f.groupValues(t, metric, medianAggregation, cluster, 1, f.start, at),
		map[string]float64{clusterA: 0.1 * 25.5 / 50})
	assertPodValues(t, f.groupValues(t, metric, medianAggregation, cluster, 2, f.start, at),
		map[string]float64{clusterA: 0.1 * 25.5 / 50, clusterB: 1})
	assertPodValues(t, f.groupValues(t, metric, medianAggregation, pod, 0, f.start, at), map[string]float64{
		clusterA + "/" + podA:    0.1 * 15.5 / 30,
		clusterA + "/" + "web-x": 0.05,
		clusterB + "/" + podB:    1,
		clusterC + "/" + podC:    0.1,
	})
	// Rates count observations and sum the groups past the top into the rest.
	assertPodValues(t, f.groupValues(t, metric, rateAggregation, pod, 2, f.start, at), map[string]float64{
		clusterA + "/" + podA:    31.0 / 60,
		clusterA + "/" + "web-x": 20.0 / 60,
		restGroup:                14.0 / 60,
	})
}

func TestReservationUsageFiltersItsReportedNodeAndSumsEveryPod(t *testing.T) {
	f := newQueryFixture(t)
	at := f.start.Truncate(time.Minute)
	for _, sample := range []struct {
		node, pod string
		value     float64
	}{{"a", "service-pod", 0.2}, {"a", "processor", 0.3}, {"b", "background", 0.8}} {
		attrs := map[string]string{
			workspaceAttributeKey: systemtenant.WorkspaceID,
			retentionAttributeKey: "1",
			clusterAttribute:      clusterA,
		}
		for i := range 4 {
			source := "before-restart"
			if i >= 2 {
				source = "after-restart"
			}
			attrs[podUIDAttribute] = "exporter-" + source
			attrs[nodeAttribute] = "exporter-node"
			point := map[string]string{"node": sample.node, "pod_uid": sample.pod, "source_id": source}
			if err := f.conn.Exec(
				t.Context(),
				"INSERT INTO otel_metrics_gauge (ResourceAttributes,Attributes,MetricName,TimeUnix,Value) VALUES (?,?,?,?,?)",
				attrs,
				point,
				"loco_pod_cpu_request_cores",
				at.Add(time.Duration(i)*10*time.Second),
				sample.value,
			); err != nil {
				t.Fatal(err)
			}
		}
	}
	req := &MetricsQuery{
		QueryMetricsParams: &observabilityv1.QueryMetricsParams{
			MetricName:      "loco_pod_cpu_request_cores",
			Aggregation:     avgAggregation,
			SumPods:         true,
			IntervalSeconds: 60,
			StartTime: timestamppb.New(
				at,
			),
			EndTime:    timestamppb.New(at.Add(time.Minute)),
			Attributes: map[string]string{"cluster": clusterA},
		},
		WorkspaceID: systemtenant.WorkspaceID,
	}
	for _, check := range []struct {
		node string
		want float64
	}{{"", 1.3}, {"a", 0.5}} {
		if check.node != "" {
			req.Attributes["node"] = check.node
		}
		series, err := f.client.QueryMetrics(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if len(series) != 1 || len(series[0].GetPoints()) != 1 {
			t.Fatalf("node %q series=%v", check.node, series)
		}
		got := series[0].GetPoints()[0].GetValue()
		if math.Abs(got-check.want) > 1e-9 {
			t.Fatalf("node %q request=%g, want %g", check.node, got, check.want)
		}
	}
}

// Reservations are point attributes on the system collector, not resource attributes
// of the application pod. Deliberately omit the application name from the resource.
func (f *queryFixture) insertReservation(t *testing.T, metric, cluster, uid string, at time.Time, value float64) {
	t.Helper()
	attrs := map[string]string{workspaceAttributeKey: systemtenant.WorkspaceID, clusterAttribute: cluster,
		retentionAttributeKey: strconv.Itoa(testRetentionDays)}
	point := map[string]string{capacitymetrics.PodUID: uid, capacitymetrics.Node: nodeA}
	if err := f.conn.Exec(t.Context(),
		"INSERT INTO otel_metrics_gauge (ResourceAttributes,Attributes,MetricName,TimeUnix,Value) VALUES (?,?,?,?,?)",
		attrs, point, metric, at, value); err != nil {
		t.Fatal(err)
	}
}

func TestPodComparisonsShareUsageRankingAndEffectiveReservations(t *testing.T) {
	for _, metric := range []struct{ usage, request, limit, reservation string }{
		{"k8s.pod.cpu.usage", "k8s.pod.cpu.request.current", "k8s.container.cpu_limit", capacitymetrics.CPU},
		{
			"k8s.pod.memory.working_set", "k8s.pod.memory.request.current",
			"k8s.container.memory_limit", capacitymetrics.Memory,
		},
	} {
		t.Run(metric.usage, func(t *testing.T) {
			f := newQueryFixture(t)
			start, end := f.singleBucket()
			pods := []string{podA, podB, podC, "pod-d"}
			for i, usage := range []float64{10, 8, 12, 1} {
				f.insertSystemSamples(
					t,
					metric.usage,
					false,
					systemSample{cluster: clusterA, pod: pods[i], at: start, value: usage},
				)
				// The first pod has no limit; it must still occupy a selected usage slot.
				if i > 0 {
					f.insertSystemSamples(
						t,
						metric.limit,
						false,
						systemSample{cluster: clusterA, pod: pods[i], container: appContainer,
							at: start, value: []float64{0, 1, 100, 200}[i]},
					)
				}
				f.insertReservation(t, metric.reservation, clusterA, pods[i], start, []float64{0.55, 0, 20, 30}[i])
			}
			// This pod peaks above the selected pods, but its average usage ranks below them.
			// Comparison lines share the same aggregation and rank their groups by usage.
			f.insertSystemSamples(
				t,
				metric.usage,
				false,
				systemSample{cluster: clusterA, pod: podC, at: start.Add(time.Minute), value: 0},
			)
			// Same UID in another cluster and an unrelated UID must not change a pod's ceiling.
			f.insertReservation(t, metric.reservation, clusterB, podB, start, 999)
			f.insertReservation(t, metric.reservation, clusterA, "other-uid", start, 999)
			f.insertSystemSamples(
				t,
				metric.limit,
				false,
				systemSample{cluster: clusterB, pod: podB, container: appContainer, at: start, value: 999},
			)
			// Container requests are intentionally different from effective pod reservations.
			containerRequest := strings.Replace(metric.limit, "_limit", "_request", 1)
			f.insertSystemSamples(t, containerRequest, false,
				systemSample{cluster: clusterA, pod: podA, container: appContainer, at: start, value: 0.1},
				systemSample{cluster: clusterA, pod: podA, container: "init", at: start, value: 0.5})
			group := observabilityv1.MetricGroup_METRIC_GROUP_POD
			assertPodValues(t, f.groupValues(t, metric.usage, avgAggregation, group, 2, start, end),
				map[string]float64{clusterA + "/" + podA: 10, clusterA + "/" + podB: 8, restGroup: 13.0 / 3})
			assertPodValues(t, f.groupValues(t, metric.request, avgAggregation, group, 2, start, end),
				map[string]float64{clusterA + "/" + podA: 0.55, clusterA + "/" + podB: 0, restGroup: 70.0 / 3})
			// A custom maximum query retains its documented maximum-based ranking.
			assertPodValues(t, f.groupValues(t, metric.request, maxAggregation, group, 2, start, end),
				map[string]float64{clusterA + "/" + podA: 0.55, clusterA + "/" + podC: 20, restGroup: 30})
			currentLimit := strings.Replace(metric.request, ".request.", ".limit.", 1)
			assertPodValues(t, f.groupValues(t, currentLimit, avgAggregation, group, 2, start, end),
				map[string]float64{clusterA + "/" + podB: 1, restGroup: 400.0 / 3})
		})
	}
}
