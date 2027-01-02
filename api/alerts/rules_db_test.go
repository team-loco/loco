package alerts

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/storagecount"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/clickhouse/clickhousetest"
	"github.com/team-loco/loco/internal/clickhouse/migrations"
	"github.com/team-loco/loco/internal/systemtenant"
)

const (
	testConns   = 2
	testTimeout = 10 * time.Second
)

// withClickHouse gives the fixture's evaluator a migrated ClickHouse database.
func withClickHouse(t *testing.T, f *fixture) *Evaluator {
	t.Helper()
	db := clickhousetest.New(t, "loco_alerts_")
	if err := migrations.Up(t.Context(), migrations.Config{DSN: db.DSN, Database: db.Name}); err != nil {
		t.Fatal(err)
	}
	client, err := chClient.NewClient(db.DSN, db.Name, testConns, testTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	e := f.evaluator()
	e.clickhouse = client
	return e
}

// registerClusters registers n clusters and returns their IDs.
func registerClusters(t *testing.T, f *fixture, n int) []string {
	t.Helper()
	dbtest.SeedRegion(t, f.pool, "us-ca-1")
	ids := make([]string, n)
	for i := range ids {
		var id uuid.UUID
		if err := f.pool.QueryRow(t.Context(), `INSERT INTO clusters
			(platforms, name, region, provider, is_active, is_default)
			VALUES (ARRAY['linux/amd64'], $1, 'us-ca-1', 'kind', true, false) RETURNING id`,
			"cluster-"+uuid.NewString()[:8]).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[i] = id.String()
	}
	return ids
}

// systemAttributes are the resource attributes of every system sample of a cluster.
func systemAttributes(cluster string) map[string]string {
	return map[string]string{
		"loco.workspace.id":   systemtenant.WorkspaceID,
		"loco.retention.days": "1",
		"loco.cluster.id":     cluster,
	}
}

// reportTelemetry stores a system node gauge from each cluster at the given time, collected every minute.
func reportTelemetry(t *testing.T, e *Evaluator, at time.Time, clusters ...string) {
	t.Helper()
	for _, cluster := range clusters {
		attrs := systemAttributes(cluster)
		attrs["k8s.node.name"] = "node"
		attrs["loco.collection.interval"] = "60s"
		if err := e.clickhouse.Conn().Exec(t.Context(),
			"INSERT INTO otel_metrics_gauge (ResourceAttributes, MetricName, TimeUnix, Value) VALUES (?, ?, ?, 1)",
			attrs, "k8s.node.cpu.usage", at); err != nil {
			t.Fatal(err)
		}
	}
}

func (e *Evaluator) staleSamples(t *testing.T, now time.Time) []sample {
	t.Helper()
	clusters, err := e.clusterNames(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	samples, err := e.telemetryStale(t.Context(), e.evaluation(t.Context(), now, clusters))
	if err != nil {
		t.Fatal(err)
	}
	return samples
}

func TestTelemetryStaleNamesEachClusterThatStoppedReporting(t *testing.T) {
	f := newFixture(t)
	e := withClickHouse(t, f)
	now := time.Now().UTC().Truncate(time.Second)
	clusters := registerClusters(t, f, 2)
	reportTelemetry(t, e, now.Add(-10*time.Minute), clusters[0])
	reportTelemetry(t, e, now.Add(-time.Minute), clusters[1], systemtenant.ControlPlaneClusterID)

	samples := e.staleSamples(t, now)
	if len(samples) != 1 || samples[0].labels[labelCluster] != clusters[0] {
		t.Fatalf("samples = %+v, want only cluster %s", samples, clusters[0])
	}
}

func TestTelemetryStaleFiresOnceWhenManyClustersStopReporting(t *testing.T) {
	f := newFixture(t)
	e := withClickHouse(t, f)
	now := time.Now().UTC().Truncate(time.Second)
	clusters := registerClusters(t, f, staleFleet+1)
	reportTelemetry(t, e, now.Add(-10*time.Minute), clusters...)
	reportTelemetry(t, e, now.Add(-time.Minute), systemtenant.ControlPlaneClusterID)

	samples := e.staleSamples(t, now)
	if len(samples) != 1 || len(samples[0].labels) != 0 || samples[0].value != staleFleet+1 {
		t.Fatalf("samples = %+v, want one fleet-wide sample counting %d clusters", samples, staleFleet+1)
	}
}

// store writes one system-tenant sample from a pod of a cluster: a gauge, or a cumulative monotonic sum with
// one start time.
func store(t *testing.T, e *Evaluator, sum bool, cluster, pod, metric string, at time.Time, value float64) {
	t.Helper()
	attrs := systemAttributes(cluster)
	attrs["loco.replica"] = pod
	attrs["k8s.pod.uid"] = cluster + "/" + pod
	attrs["k8s.container.name"] = "main"
	query := "INSERT INTO otel_metrics_gauge (ResourceAttributes, MetricName, TimeUnix, Value) VALUES (?, ?, ?, ?)"
	args := []any{attrs, metric, at, value}
	if sum {
		query = "INSERT INTO otel_metrics_sum (ResourceAttributes, MetricName, StartTimeUnix, TimeUnix, Value, " +
			"AggregationTemporality, IsMonotonic) VALUES (?, ?, ?, ?, ?, 2, true)"
		args = []any{attrs, metric, time.Unix(0, 0), at, value}
	}
	if err := e.clickhouse.Conn().Exec(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

// evaluateRule runs the evaluator's rule of that name at now.
func evaluateRule(t *testing.T, e *Evaluator, name string, now time.Time) []sample {
	t.Helper()
	clusters, err := e.clusterNames(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = storagecount.New(e.queries).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, r := range e.ruleList() {
		if r.name == name {
			samples, err := r.eval(t.Context(), e.evaluation(t.Context(), now, clusters))
			if err != nil {
				t.Fatal(err)
			}
			return samples
		}
	}
	t.Fatalf("no rule %s", name)
	return nil
}

// labelSets is each sample's labels, joined in a fixed order.
func labelSets(samples []sample) []string {
	sets := make([]string, len(samples))
	for i, s := range samples {
		sets[i] = s.labels[labelCluster] + "/" + s.labels[labelPod] + "/" + s.labels[labelResource] + "/" +
			s.labels[labelDisk]
	}
	slices.Sort(sets)
	return sets
}

func TestClickHouseDiskNearFullReadsEachDisk(t *testing.T) {
	f := newFixture(t)
	e := withClickHouse(t, f)
	e.cfg.ClickHouseDiskPercent = 1
	samples := evaluateRule(t, e, "ClickHouseDiskNearFull", time.Now())
	if len(samples) == 0 || samples[0].labels[labelDisk] == "" || samples[0].value <= 0 || samples[0].value > 1 {
		t.Fatalf("samples at a 1%% threshold = %+v, want each disk's used share", samples)
	}
	e.cfg.ClickHouseDiskPercent = percent
	if samples = evaluateRule(t, e, "ClickHouseDiskNearFull", time.Now()); len(samples) != 0 {
		t.Fatalf("samples at a 100%% threshold = %+v, want none", samples)
	}
}

func TestCollectorQueueBackingUpComparesFillToTheThreshold(t *testing.T) {
	f := newFixture(t)
	e := withClickHouse(t, f)
	e.cfg.CollectorQueuePercent = 80
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Add(-time.Minute)
	for pod, size := range map[string]float64{"full": 80, "below": 79} {
		store(t, e, false, testCluster, pod, "otelcol_exporter_queue_size", at, size)
		store(t, e, false, testCluster, pod, "otelcol_exporter_queue_capacity", at, 100)
	}
	samples := evaluateRule(t, e, "CollectorQueueBackingUp", now)
	if got := labelSets(samples); !slices.Equal(got, []string{testCluster + "/full//"}) || samples[0].value != 0.8 {
		t.Fatalf("samples = %+v, want only the full queue at 0.8", samples)
	}
}

func TestServiceNearLimitNamesTheResourceOverItsLimit(t *testing.T) {
	f := newFixture(t)
	e := withClickHouse(t, f)
	e.cfg.PodLimitPercent = 90
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Add(-time.Minute)
	store(t, e, false, testCluster, "api", "k8s.pod.cpu.usage", at, 0.95)
	store(t, e, false, testCluster, "api", "k8s.container.cpu_limit", at, 1)
	store(t, e, false, testCluster, "api", "k8s.pod.memory.working_set", at, 100)
	store(t, e, false, testCluster, "api", "k8s.container.memory_limit", at, 1000)
	samples := evaluateRule(t, e, "ServiceNearLimit", now)
	if got := labelSets(samples); !slices.Equal(got, []string{testCluster + "/api/cpu/"}) {
		t.Fatalf("samples = %+v, want only the API pod's CPU", samples)
	}
}

func TestCounterRulesReadTheirOwnCounters(t *testing.T) {
	f := newFixture(t)
	e := withClickHouse(t, f)
	e.cfg.AgentReconnects = 3
	now := time.Now().UTC().Truncate(time.Second)
	grow := func(cluster, metric string, by float64) {
		store(t, e, true, cluster, "pod", metric, now.Add(-4*time.Minute), 10)
		store(t, e, true, cluster, "pod", metric, now.Add(-time.Minute), 10+by)
	}
	grow("exporting", "otelcol_exporter_send_failed_spans", 1)
	grow("refused", "loco.ingest.failed_requests", 1)
	grow("reconnecting", "loco.agent.sync.reconnects", 3)
	grow("steady", "loco.agent.sync.reconnects", 2)
	for rule, cluster := range map[string]string{
		"CollectorExportFailing": "exporting",
		"IngestRefused":          "refused",
		"AgentReconnecting":      "reconnecting",
	} {
		if got := labelSets(evaluateRule(t, e, rule, now)); !slices.Equal(got, []string{cluster + "///"}) {
			t.Errorf("%s = %v, want only cluster %s", rule, got, cluster)
		}
	}
}
