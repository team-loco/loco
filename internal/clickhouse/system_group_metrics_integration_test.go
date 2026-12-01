package clickhouse

import (
	"strconv"
	"testing"
	"time"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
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
)

type systemSample struct {
	cluster, pod string
	at           time.Time
	value        float64
}

// insertSystemSamples writes system-tenant gauges, or delta sums covering the minute before each
// sample, with a copy under a workspace that installation queries must not read.
func (f *queryFixture) insertSystemSamples(t *testing.T, metric string, sum bool, samples ...systemSample) {
	t.Helper()
	for _, sample := range samples {
		for _, workspaceID := range []string{systemtenant.WorkspaceID, testWorkspaceID} {
			attrs := map[string]string{
				workspaceAttributeKey: workspaceID,
				componentAttribute:    "loco-controller",
				clusterAttribute:      sample.cluster,
				podAttribute:          sample.pod,
				nodeAttribute:         sample.cluster + "-node",
				retentionAttributeKey: strconv.Itoa(testRetentionDays),
			}
			value := sample.value
			if workspaceID != systemtenant.WorkspaceID {
				value = 1000
			}
			query := "INSERT INTO otel_metrics_gauge (ResourceAttributes, MetricName, TimeUnix, Value) VALUES (?, ?, ?, ?)"
			args := []any{attrs, metric, sample.at, value}
			if sum {
				query = "INSERT INTO otel_metrics_sum (ResourceAttributes, MetricName, StartTimeUnix, TimeUnix, Value, " +
					"AggregationTemporality, IsMonotonic) VALUES (?, ?, ?, ?, ?, 1, true)"
				args = []any{attrs, metric, sample.at.Add(-time.Minute), sample.at, value}
			}
			if err := f.conn.Exec(t.Context(), query, args...); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// groupValues queries one bucket per series and keys each value by its group label, or rest.
func (f *queryFixture) groupValues(
	t *testing.T,
	metric, aggregation string,
	group observabilityv1.MetricGroup,
	top int32,
	start, end time.Time,
) map[string]float64 {
	t.Helper()
	series, err := f.client.QueryMetrics(t.Context(), &observabilityv1.QueryMetricsRequest{
		WorkspaceId:     systemtenant.WorkspaceID,
		Installation:    true,
		StartTime:       timestamppb.New(start),
		EndTime:         timestamppb.New(end),
		MetricName:      metric,
		IntervalSeconds: int32(end.Sub(start).Seconds()),
		Aggregation:     aggregation,
		GroupBy:         group,
		TopGroups:       top,
	})
	if err != nil {
		t.Fatal(err)
	}
	attribute := groupAttributes[group]
	values := map[string]float64{}
	for _, s := range series {
		if len(s.GetPoints()) != 1 {
			t.Fatalf("series = %v, want one point", s)
		}
		name, ok := s.GetLabels()[attribute]
		if s.GetRest() == ok {
			t.Fatalf("series %v: rest = %v with %s label present = %v", s, s.GetRest(), attribute, ok)
		}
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
	const metric = "k8s.node.cpu.usage"
	f.insertSystemSamples(t, metric, false,
		systemSample{clusterA, podA, f.start, 1},
		systemSample{clusterA, podA, f.start.Add(time.Minute), 3},
		systemSample{clusterB, podB, f.start, 5},
		systemSample{systemtenant.ControlPlaneClusterID, "pod-api", f.start, 7},
	)
	cluster := observabilityv1.MetricGroup_METRIC_GROUP_CLUSTER
	assertPodValues(t, f.groupValues(t, metric, avgAggregation, cluster, 0, f.start, f.end),
		map[string]float64{clusterA: 2, clusterB: 5, systemtenant.ControlPlaneClusterID: 7})
	assertPodValues(t, f.groupValues(t, metric, maxAggregation, cluster, 0, f.start, f.end),
		map[string]float64{clusterA: 3, clusterB: 5, systemtenant.ControlPlaneClusterID: 7})
}

func TestInstallationGaugesSplitByPod(t *testing.T) {
	f := newQueryFixture(t)
	const metric = "workqueue_depth"
	f.insertSystemSamples(t, metric, false,
		systemSample{clusterA, "leader", f.start, 4},
		systemSample{clusterA, "standby", f.start, 0},
	)
	assertPodValues(t,
		f.groupValues(t, metric, maxAggregation, observabilityv1.MetricGroup_METRIC_GROUP_POD, 0, f.start, f.end),
		map[string]float64{"leader": 4, "standby": 0})
}

func TestInstallationGaugesKeepTopGroupsAndFoldTheRest(t *testing.T) {
	f := newQueryFixture(t)
	const metric = "k8s.node.cpu.usage"
	f.insertSystemSamples(t, metric, false,
		systemSample{clusterA, podA, f.start, 1},
		systemSample{clusterB, podB, f.start, 3},
		systemSample{clusterB, podB, f.start.Add(time.Minute), 3},
		systemSample{clusterC, podC, f.start, 6},
		systemSample{clusterD, "pod-d", f.start, 2},
		systemSample{clusterD, "pod-d", f.start.Add(time.Minute), 10},
	)
	cluster := observabilityv1.MetricGroup_METRIC_GROUP_CLUSTER
	// Ranked by the aggregate over the range: avg d=6, c=6, b=3, a=1; max d=10, c=6, b=3, a=1.
	assertPodValues(t, f.groupValues(t, metric, avgAggregation, cluster, 2, f.start, f.end),
		map[string]float64{clusterC: 6, clusterD: 6, restGroup: (1.0 + 3 + 3) / 3})
	assertPodValues(t, f.groupValues(t, metric, maxAggregation, cluster, 1, f.start, f.end),
		map[string]float64{clusterD: 10, restGroup: 6})
	assertPodValues(t, f.groupValues(t, metric, maxAggregation, cluster, 4, f.start, f.end),
		map[string]float64{clusterA: 1, clusterB: 3, clusterC: 6, clusterD: 10})
}

func TestInstallationRatesKeepTopGroupsAndSumTheRest(t *testing.T) {
	f := newQueryFixture(t)
	const metric = "controller_runtime_reconcile_total"
	at := f.start.Add(time.Minute)
	f.insertSystemSamples(t, metric, true,
		systemSample{clusterA, podA, at, 60},
		systemSample{clusterB, podB, at, 120},
		systemSample{clusterC, podC, at, 600},
		systemSample{clusterC, "pod-c2", at, 60},
	)
	cluster := observabilityv1.MetricGroup_METRIC_GROUP_CLUSTER
	assertPodValues(t, f.groupValues(t, metric, rateAggregation, cluster, 0, f.start, at),
		map[string]float64{clusterA: 1, clusterB: 2, clusterC: 11})
	assertPodValues(t, f.groupValues(t, metric, rateAggregation, cluster, 1, f.start, at),
		map[string]float64{clusterC: 11, restGroup: 3})
	assertPodValues(t,
		f.groupValues(t, metric, rateAggregation, observabilityv1.MetricGroup_METRIC_GROUP_POD, 2, f.start, at),
		map[string]float64{podC: 10, podB: 2, restGroup: 2})
}
