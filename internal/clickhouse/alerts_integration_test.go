package clickhouse

import (
	"maps"
	"math"
	"testing"
	"time"

	"github.com/team-loco/loco/internal/clickhouse/clickhousetest"
	"github.com/team-loco/loco/internal/clickhouse/migrations"
	"github.com/team-loco/loco/internal/systemtenant"
)

const (
	drainedPod     = "drained"
	busyPod        = "busy"
	twoQueuesPod   = "two"
	growingCluster = "growing"
	otherTenant    = "tenant"
	alertLookback  = 5 * time.Minute
	cumulative     = 2
	containerLabel = "k8s.container.name"
)

type alertSample struct {
	workspace, cluster, pod, container, metric, exporter string
	at                                                   time.Time
	value                                                float64
	// started is a counter's start time; the zero time is one start shared by every sample.
	started time.Time
}

func newAlertClient(t *testing.T) *Client {
	t.Helper()
	db := clickhousetest.New(t, "loco_obs_alerts_test_")
	if err := migrations.Up(t.Context(), migrations.Config{DSN: db.DSN, Database: db.Name}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	client, err := NewClient(db.DSN, db.Name, testMaxConns, testQueryTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

// insertAlertSamples writes gauges, or cumulative monotonic sums when sum is set.
func insertAlertSamples(t *testing.T, client *Client, sum bool, samples ...alertSample) {
	t.Helper()
	for _, s := range samples {
		workspace := s.workspace
		if workspace == "" {
			workspace = systemtenant.WorkspaceID
		}
		attrs := map[string]string{
			workspaceAttributeKey: workspace,
			retentionAttributeKey: "1",
			clusterAttribute:      s.cluster,
			replicaAttribute:      s.pod,
			podUIDAttribute:       s.cluster + "/" + s.pod,
			containerLabel:        s.container,
		}
		point := map[string]string{"exporter": s.exporter}
		query := "INSERT INTO otel_metrics_gauge (ResourceAttributes, Attributes, MetricName, TimeUnix, Value) " +
			"VALUES (?, ?, ?, ?, ?)"
		args := []any{attrs, point, s.metric, s.at, s.value}
		if sum {
			query = "INSERT INTO otel_metrics_sum (ResourceAttributes, MetricName, StartTimeUnix, TimeUnix, Value, " +
				"AggregationTemporality, IsMonotonic) VALUES (?, ?, ?, ?, ?, ?, true)"
			args = []any{attrs, s.metric, s.started, s.at, s.value, cumulative}
		}
		if err := client.Conn().Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
}

// byPod keys alert values by cluster and pod.
func byPod(values []AlertValue) map[string]float64 {
	keyed := map[string]float64{}
	for _, v := range values {
		keyed[v.Cluster+"/"+v.Pod] = v.Value
	}
	return keyed
}

func assertAlertValues(t *testing.T, got []AlertValue, want map[string]float64) {
	t.Helper()
	keyed := byPod(got)
	if !maps.EqualFunc(keyed, want, func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }) {
		t.Fatalf("values = %v, want %v", keyed, want)
	}
}

func TestQueuesAboveComparesEachPodsNewestSizeToItsCapacity(t *testing.T) {
	client := newAlertClient(t)
	now := time.Now().UTC().Truncate(time.Second)
	const size, capacity = "otelcol_exporter_queue_size", "otelcol_exporter_queue_capacity"
	insertAlertSamples(
		t,
		client,
		false,
		// Drained: its newest size is low although an earlier one was over the threshold.
		alertSample{cluster: "a", pod: drainedPod, metric: size, at: now.Add(-3 * time.Minute), value: 95},
		alertSample{cluster: "a", pod: drainedPod, metric: size, at: now.Add(-time.Minute), value: 10},
		alertSample{cluster: "a", pod: drainedPod, metric: capacity, at: now.Add(-time.Minute), value: 100},
		alertSample{cluster: "a", pod: "full", metric: size, at: now.Add(-time.Minute), value: 85},
		alertSample{cluster: "a", pod: "full", metric: capacity, at: now.Add(-time.Minute), value: 100},
		// Two queues: the small one is 85% full although the large one holds more.
		alertSample{
			cluster:  "b",
			pod:      twoQueuesPod,
			exporter: "small",
			metric:   size,
			at:       now.Add(-time.Minute),
			value:    85,
		},
		alertSample{
			cluster:  "b",
			pod:      "two",
			exporter: "small",
			metric:   capacity,
			at:       now.Add(-time.Minute),
			value:    100,
		},
		alertSample{
			cluster:  "b",
			pod:      twoQueuesPod,
			exporter: "large",
			metric:   size,
			at:       now.Add(-time.Minute),
			value:    90,
		},
		alertSample{
			cluster:  "b",
			pod:      "two",
			exporter: "large",
			metric:   capacity,
			at:       now.Add(-time.Minute),
			value:    1000,
		},
		alertSample{cluster: "b", pod: "below", metric: size, at: now.Add(-time.Minute), value: 79},
		alertSample{cluster: "b", pod: "below", metric: capacity, at: now.Add(-time.Minute), value: 100},
		// Too old to count, and another tenant's queue.
		alertSample{cluster: "b", pod: "old", metric: size, at: now.Add(-10 * time.Minute), value: 100},
		alertSample{cluster: "b", pod: "old", metric: capacity, at: now.Add(-10 * time.Minute), value: 100},
		alertSample{workspace: otherTenant, cluster: "b", pod: otherTenant, metric: size, at: now, value: 100},
		alertSample{workspace: otherTenant, cluster: "b", pod: otherTenant, metric: capacity, at: now, value: 100},
	)
	got, err := client.QueuesAbove(t.Context(), now.Add(-alertLookback), 0.8)
	if err != nil {
		t.Fatal(err)
	}
	assertAlertValues(t, got, map[string]float64{"a/full": 0.85, "b/" + twoQueuesPod: 0.85})
}

func TestPodLimitsAboveDividesUsageBySummedContainerLimits(t *testing.T) {
	client := newAlertClient(t)
	now := time.Now().UTC().Truncate(time.Second)
	const usage, limit = "k8s.pod.memory.working_set", "k8s.container.memory_limit"
	at := now.Add(-time.Minute)
	insertAlertSamples(t, client, false,
		alertSample{cluster: "a", pod: busyPod, metric: usage, at: at, value: 950},
		alertSample{cluster: "a", pod: busyPod, container: "app", metric: limit, at: at, value: 500},
		alertSample{cluster: "a", pod: busyPod, container: "sidecar", metric: limit, at: at, value: 500},
		alertSample{cluster: "a", pod: "idle", metric: usage, at: at, value: 400},
		alertSample{cluster: "a", pod: "idle", container: "app", metric: limit, at: at, value: 1000},
		alertSample{cluster: "a", pod: "unlimited", metric: usage, at: at, value: 400},
	)
	got, err := client.PodLimitsAbove(t.Context(), PodMemory, now.Add(-alertLookback), 0.9)
	if err != nil {
		t.Fatal(err)
	}
	assertAlertValues(t, got, map[string]float64{"a/" + busyPod: 0.95})
}

func TestIncreasesAboveCountsGrowthSinceEachSeriesPreviousSample(t *testing.T) {
	client := newAlertClient(t)
	now := time.Now().UTC().Truncate(time.Second)
	const failed = "loco.ingest.failed_requests"
	insertAlertSamples(
		t,
		client,
		true,
		// Grew by 2 and 3 in range, the first from a sample before the range.
		alertSample{cluster: growingCluster, metric: failed, at: now.Add(-8 * time.Minute), value: 10},
		alertSample{cluster: growingCluster, metric: failed, at: now.Add(-4 * time.Minute), value: 12},
		alertSample{cluster: growingCluster, metric: failed, at: now.Add(-2 * time.Minute), value: 15},
		// Restarted: its newest value counts whole.
		alertSample{cluster: "restarted", metric: failed, at: now.Add(-4 * time.Minute), value: 100},
		alertSample{cluster: "restarted", metric: failed, at: now.Add(-time.Minute), value: 2},
		// Restarted with a new start time and a higher value: the newest value still counts whole.
		alertSample{cluster: "renewed", metric: failed, at: now.Add(-4 * time.Minute), value: 1},
		alertSample{
			cluster: "renewed",
			metric:  failed,
			at:      now.Add(-time.Minute),
			value:   3,
			started: now.Add(-2 * time.Minute),
		},
		// Its only earlier sample is past the lookback, so its one sample in range has no growth to count.
		alertSample{cluster: "unknown", metric: failed, at: now.Add(-20 * time.Minute), value: 0},
		alertSample{cluster: "unknown", metric: failed, at: now.Add(-3 * time.Minute), value: 50},
		// Steady.
		alertSample{cluster: "steady", metric: failed, at: now.Add(-4 * time.Minute), value: 7},
		alertSample{cluster: "steady", metric: failed, at: now.Add(-2 * time.Minute), value: 7},
	)
	since := now.Add(-alertLookback)
	got, err := client.IncreasesAbove(t.Context(), []string{failed}, since, now, alertLookback, 1)
	if err != nil {
		t.Fatal(err)
	}
	assertAlertValues(t, got, map[string]float64{growingCluster + "/": 5, "restarted/": 2, "renewed/": 3})
	if got, err = client.IncreasesAbove(t.Context(), []string{failed}, since, now, alertLookback, 3); err != nil {
		t.Fatal(err)
	}
	assertAlertValues(t, got, map[string]float64{growingCluster + "/": 5, "renewed/": 3})
}

func TestFailedInsertsCountsInsertsThatFailed(t *testing.T) {
	client := newAlertClient(t)
	since := time.Now().Add(-time.Second)
	err := client.Conn().Exec(t.Context(),
		"INSERT INTO otel_metrics_gauge (Value) SELECT toFloat64(throwIf(number = 0)) FROM numbers(1)")
	if err == nil {
		t.Fatal("the failing insert succeeded")
	}
	if err = client.Conn().Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	failed, err := client.FailedInserts(t.Context(), since)
	if err != nil {
		t.Fatal(err)
	}
	if failed == 0 {
		t.Fatal("failed inserts = 0 after an insert failed")
	}
}
