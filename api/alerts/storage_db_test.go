package alerts

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/team-loco/loco/api/storagecount"
)

const storageTenantSQL = `
WITH creator AS (INSERT INTO users (email) VALUES (gen_random_uuid() || '@example.test') RETURNING id),
org AS (INSERT INTO organizations (name) VALUES (gen_random_uuid()::text) RETURNING id),
ws AS (INSERT INTO workspaces (org_id, name, created_by) SELECT org.id, 'w', creator.id FROM org, creator
  RETURNING id, org_id, created_by)
INSERT INTO environments (workspace_id, slug, name, created_by)
  SELECT id, 'production', 'production', created_by FROM ws
RETURNING id, (SELECT org_id FROM ws)`

const storageItemSQL = `
WITH res AS (INSERT INTO resources (workspace_id, slug, partial, name, type, description, created_by)
  SELECT workspace_id, $2, $2, $2, $3, '', created_by FROM environments WHERE id = $1 RETURNING id, workspace_id),
env AS (INSERT INTO resource_environments (resource_id, environment_id, workspace_id, spec, spec_version)
  SELECT id, $1, workspace_id, '{}', 1 FROM res),
placed AS (INSERT INTO placements (resource_id, environment_id, cluster_id, region, desired_spec)
  SELECT id, $1, $4, 'us-ca-1', '{}' FROM res)
SELECT id FROM res`

// tenant is an organization with one environment, whose volumes and buckets run on one cluster.
type tenant struct {
	*fixture
	org, environment uuid.UUID
	cluster          string
}

func (f *fixture) tenant(t *testing.T, cluster string) tenant {
	t.Helper()
	owner := tenant{fixture: f, cluster: cluster}
	if err := f.pool.QueryRow(t.Context(), storageTenantSQL).Scan(&owner.environment, &owner.org); err != nil {
		t.Fatal(err)
	}
	return owner
}

func (f *fixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

// add creates a resource and applies set, an SQL assignment, to its placement.
func (o tenant) add(t *testing.T, name, kind, set string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := o.pool.QueryRow(t.Context(), storageItemSQL, o.environment, name, kind, o.cluster).Scan(&id); err != nil {
		t.Fatal(err)
	}
	o.exec(t, "UPDATE placements SET "+set+" WHERE resource_id = $1", id)
	return id
}

const (
	healthyDisk = "volume_size_gib = 1, volume_disk_since = now() - interval '9 days'"
	failedDisk  = "problem_reason = 'volume_not_ready', problem_since = now()"
)

// backedUp adds a volume with a disk and its backup report.
func (o tenant) backedUp(t *testing.T, name, failingSince, lastBackup string) uuid.UUID {
	t.Helper()
	id := o.add(t, name, kindVolume, healthyDisk)
	o.exec(t, "INSERT INTO volume_backups (resource_id, environment_id, report) VALUES ($1, $2, '{}')",
		id, o.environment)
	o.exec(t, `UPDATE placements SET backup_failing_since = now() - NULLIF($2, '')::interval,
		last_daily_backup_at = now() - NULLIF($3, '')::interval WHERE resource_id = $1`, id, failingSince, lastBackup)
	return id
}

func (f *fixture) backUp(t *testing.T, cluster, since string) {
	t.Helper()
	f.exec(t, `UPDATE clusters SET volume_backups = true, volume_backups_since = now() - $2::interval WHERE id = $1`,
		cluster, since)
}

// wantOnly checks that the rule found the named items in the cluster and nothing else.
func wantOnly(t *testing.T, samples []sample, cluster string, names ...string) {
	t.Helper()
	if len(names) == 0 {
		if len(samples) != 0 {
			t.Fatalf("samples = %+v, want none", samples)
		}
		return
	}
	if len(samples) != 1 || samples[0].labels[labelCluster] != cluster || samples[0].value != float64(len(names)) {
		t.Fatalf("samples = %+v, want %d in cluster %s", samples, len(names), cluster)
	}
	for _, name := range names[:min(len(names), 2)] {
		if !strings.Contains(samples[0].summary, name) {
			t.Fatalf("summary = %q, want it to name %s", samples[0].summary, name)
		}
	}
}

func TestEachStorageProblemRaisesOnlyItsOwnAlert(t *testing.T) {
	f := newFixture(t)
	e := f.evaluator()
	clusters := registerClusters(t, f, 2)
	o := f.tenant(t, clusters[0])
	f.backUp(t, clusters[0], "9 days")
	f.backUp(t, clusters[1], "9 days")

	o.add(t, "lost", kindVolume, "volume_disk_since = now(), "+failedDisk)
	o.add(t, "uncreated", kindVolume, failedDisk)
	o.add(t, "ungrown", kindVolume, healthyDisk+", "+failedDisk)
	o.add(t, "unapplied", kindVolume, healthyDisk+", apply_failed = true, problem_since = now()")
	restoring := o.add(t, "unrestored", kindVolume, failedDisk)
	f.exec(t, `UPDATE resource_environments SET spec = '{"restoreFrom":{}}' WHERE resource_id = $1`, restoring)
	f.exec(t, "UPDATE placements SET backup_failing_since = now() WHERE resource_id = $1", restoring)
	o.add(t, "badbucket", kindBucket, "problem_reason = 'reconcile_failed', problem_since = now()")
	o.add(t, "goodbucket", kindBucket, "problem_reason = ''")
	unreachable := o.backedUp(t, "unreachable", "", "1 hour")
	service := o.add(t, "web", "service", "problem_reason = 'unschedulable', problem_since = now()")
	f.exec(t, "INSERT INTO volume_mounts (resource_id, environment_id, volume_id) VALUES ($1, $2, $3)",
		service, o.environment, unreachable)
	o.backedUp(t, "failing", "1 hour", "3 days")
	o.backedUp(t, "overdue", "", "3 days")
	o.backedUp(t, "neverbacked", "", "")

	for rule, names := range map[string][]string{
		"VolumeLost":           {"lost"},
		"VolumeNotCreated":     {"uncreated"},
		"VolumeNotUpdated":     {"ungrown", "unapplied"},
		"VolumeRestoreFailing": {"unrestored"},
		"VolumeUnreachable":    {"unreachable"},
		"VolumeBackupFailing":  {"failing"},
		"VolumeBackupOverdue":  {"neverbacked", "overdue"},
		"BucketNotReady":       {"badbucket"},
	} {
		t.Run(rule, func(t *testing.T) {
			wantOnly(t, evaluateRule(t, e, rule, time.Now()), clusters[0], names...)
		})
	}
}

func TestStorageAlertsNameTwoOfMany(t *testing.T) {
	f := newFixture(t)
	cluster := registerClusters(t, f, 1)[0]
	o := f.tenant(t, cluster)
	for _, name := range []string{"first", "second", "third"} {
		o.add(t, name, kindVolume, failedDisk)
	}
	samples := evaluateRule(t, f.evaluator(), "VolumeNotCreated", time.Now())
	wantOnly(t, samples, cluster, "first", "second", "third")
	if strings.Contains(samples[0].summary, "third") || !strings.Contains(samples[0].summary, "3 volumes") {
		t.Fatalf("summary = %q, want three volumes and two names", samples[0].summary)
	}
}

func TestStorageAlertsSkipWhatNobodyCanFix(t *testing.T) {
	f := newFixture(t)
	e := f.evaluator()
	cluster := registerClusters(t, f, 1)[0]
	o := f.tenant(t, cluster)
	id := o.add(t, "data", kindVolume, failedDisk)
	wantOnly(t, evaluateRule(t, e, "VolumeNotCreated", time.Now()), cluster, "data")

	for name, change := range map[string][2]string{
		"volume being deleted": {
			"UPDATE resource_environments SET volume_delete_after = now() WHERE resource_id = $1",
			"UPDATE resource_environments SET volume_delete_after = NULL WHERE resource_id = $1",
		},
		"suspended organization": {
			"UPDATE organizations SET suspended_at = now(), suspension_reason = 'unpaid' WHERE $1::uuid IS NOT NULL",
			"UPDATE organizations SET suspended_at = NULL, suspension_reason = NULL WHERE $1::uuid IS NOT NULL",
		},
		"removed cluster": {
			"UPDATE clusters SET removed_at = now() WHERE $1::uuid IS NOT NULL",
			"UPDATE clusters SET removed_at = NULL WHERE $1::uuid IS NOT NULL",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f.exec(t, change[0], id)
			wantOnly(t, evaluateRule(t, e, "VolumeNotCreated", time.Now()), cluster)
			f.exec(t, change[1], id)
			wantOnly(t, evaluateRule(t, e, "VolumeNotCreated", time.Now()), cluster, "data")
		})
	}
}

func TestBackupsAreNotOverdueRightAfterTheClusterStartsMakingThem(t *testing.T) {
	f := newFixture(t)
	e := f.evaluator()
	cluster := registerClusters(t, f, 1)[0]
	o := f.tenant(t, cluster)
	o.backedUp(t, "data", "", "3 days")
	failing := o.backedUp(t, "failing", "1 hour", "3 days")
	wantOnly(t, evaluateRule(t, e, "VolumeBackupFailing", time.Now()), cluster)
	o.exec(t, "DELETE FROM placements WHERE resource_id = $1", failing)
	wantOnly(t, evaluateRule(t, e, "VolumeBackupOverdue", time.Now()), cluster)
	wantOnly(t, evaluateRule(t, e, "VolumeBackupsOff", time.Now()), cluster, "holds volumes")

	f.backUp(t, cluster, "1 day")
	wantOnly(t, evaluateRule(t, e, "VolumeBackupOverdue", time.Now()), cluster)
	wantOnly(t, evaluateRule(t, e, "VolumeBackupsOff", time.Now()), cluster)

	f.backUp(t, cluster, "3 days")
	wantOnly(t, evaluateRule(t, e, "VolumeBackupOverdue", time.Now()), cluster, "data")
}

// countAt stores the counts as made after the fixture's start, and evaluates the rules at that time.
func (f *fixture) countAt(t *testing.T, e *Evaluator, after time.Duration) {
	t.Helper()
	if err := storagecount.New(e.queries).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "UPDATE cluster_storage SET counted_at = $1", f.start.Add(after))
	f.at(t, e, after)
}

func TestAStorageAlertFiresWhenARoundTakesFourMinutes(t *testing.T) {
	f := newFixture(t)
	f.tenant(t, registerClusters(t, f, 1)[0]).add(t, "data", kindVolume, failedDisk)
	e := f.evaluator(f.evaluator().storageRules()...)
	f.countAt(t, e, 0)
	f.at(t, e, 3*time.Minute+30*time.Second)
	f.countAt(t, e, 4*time.Minute)
	f.at(t, e, testPendingFor)
	f.assertDelivered(t, "alert.firing")
}

func TestAnOldCountStartsAndEndsNoStorageAlert(t *testing.T) {
	f := newFixture(t)
	cluster := registerClusters(t, f, 1)[0]
	o := f.tenant(t, cluster)
	e := f.evaluator(f.evaluator().storageRules()...)
	lost := o.add(t, "data", kindVolume, failedDisk)
	f.countAt(t, e, 0)
	f.at(t, e, 3*testPendingFor)
	f.assertDelivered(t)

	f.countAt(t, e, 4*testPendingFor)
	f.countAt(t, e, 5*testPendingFor)
	f.assertDelivered(t, "alert.firing")
	f.at(t, e, 8*testPendingFor)
	f.at(t, e, 9*testPendingFor)
	f.assertDelivered(t, "alert.firing", "alert.firing")
	if last := f.delivered(t)[1]; !strings.Contains(string(last.Data), "StorageCountStale") {
		t.Fatalf("payload = %s, want StorageCountStale", last.Data)
	}

	f.exec(t, "UPDATE placements SET problem_reason = '' WHERE resource_id = $1", lost)
	f.countAt(t, e, 10*testPendingFor)
	f.countAt(t, e, 11*testPendingFor)
	f.assertDelivered(t, "alert.firing", "alert.firing", "alert.resolved", "alert.resolved")
}

func TestStorageCountStale(t *testing.T) {
	f := newFixture(t)
	e := f.evaluator()
	clusters := registerClusters(t, f, 5)
	recent, old, uncounted, joined, removed := clusters[0], clusters[1], clusters[2], clusters[3], clusters[4]
	now := time.Now()
	evaluateRule(t, e, "StorageCountStale", now)
	f.exec(t, "DELETE FROM cluster_storage WHERE cluster_id IN ($1, $2)", uncounted, joined)
	f.exec(t, "UPDATE cluster_storage SET counted_at = $1", now.Add(-11*time.Minute))
	f.exec(t, "UPDATE cluster_storage SET counted_at = $2 WHERE cluster_id = $1", recent, now.Add(-9*time.Minute))
	f.exec(t, "UPDATE clusters SET created_at = $1", now.Add(-time.Hour))
	f.exec(t, "UPDATE clusters SET created_at = $2 WHERE id = $1", joined, now.Add(-9*time.Minute))
	f.exec(t, "UPDATE clusters SET removed_at = now() WHERE id = $1", removed)
	f.exec(t, "INSERT INTO cluster_heartbeats (cluster_id, silent_since) VALUES ($1, now())", old)

	set, err := e.clusterNames(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	samples, err := storageCountsStale(t.Context(), e.evaluation(t.Context(), now, set))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, s := range samples {
		got[s.labels[labelCluster]] = true
	}
	if want := map[string]bool{old: true, uncounted: true}; !maps.Equal(got, want) {
		t.Errorf("stale = %v, want the silent cluster %s and the uncounted one %s", got, old, uncounted)
	}

	// Only the silent cluster's count is old at both evaluations.
	f.exec(t, "UPDATE clusters SET removed_at = now() WHERE id = $1", uncounted)
	rules := e.storageRules()
	e = f.evaluator(rules[slices.IndexFunc(rules, func(r rule) bool { return r.name == "StorageCountStale" })])
	f.start = now
	f.at(t, e, 0)
	f.at(t, e, testPendingFor)
	f.assertDelivered(t, "alert.firing")
}

func TestAStorageAlertStaysWhileItsClusterIsSilent(t *testing.T) {
	f := newFixture(t)
	cluster := registerClusters(t, f, 1)[0]
	o := f.tenant(t, cluster)
	lost := o.add(t, "data", kindVolume, failedDisk)
	e := f.evaluator(f.evaluator().storageRules()...)
	f.countAt(t, e, 0)
	f.countAt(t, e, testPendingFor)
	f.assertDelivered(t, "alert.firing")

	f.exec(t, "INSERT INTO cluster_heartbeats (cluster_id, silent_since) VALUES ($1, now())", cluster)
	o.add(t, "late", kindBucket, "problem_reason = 'reconcile_failed', problem_since = now()")
	f.countAt(t, e, 2*testPendingFor)
	f.countAt(t, e, 4*testPendingFor)
	f.assertDelivered(t, "alert.firing")

	f.exec(t, "UPDATE cluster_heartbeats SET silent_since = NULL, last_heartbeat = now(), health_status = 'healthy'")
	f.exec(t, "UPDATE placements SET problem_reason = ''")
	f.exec(t, "UPDATE placements SET volume_size_gib = 1 WHERE resource_id = $1", lost)
	f.exec(t, "UPDATE clusters SET volume_backups = true")
	f.countAt(t, e, 5*testPendingFor)
	f.countAt(t, e, 6*testPendingFor)
	f.assertDelivered(t, "alert.firing", "alert.resolved")
}

func TestVolumePoolMissing(t *testing.T) {
	f := newFixture(t)
	clusters := registerClusters(t, f, 4)
	pool := func(server string, size int) string {
		return fmt.Sprintf(`{"server": %q, "name": "data/pool", "size": %d, "used": 0, "promised": 0}`, server, size)
	}
	for i, pools := range []*string{
		new("[" + pool("made", 100) + "," + pool("unmade", 0) + "]"),
		new("[]"),
		new("[" + pool("made", 100) + "]"),
		nil,
	} {
		f.exec(t, `INSERT INTO cluster_heartbeats (cluster_id, last_heartbeat, health_status, volume_pools)
			VALUES ($1, now(), 'healthy', $2)`, clusters[i], pools)
	}
	got := map[string]string{}
	for _, s := range evaluateRule(t, f.evaluator(), "VolumePoolMissing", time.Now()) {
		got[s.labels[labelCluster]] = s.summary
	}
	if len(got) != 2 || !strings.Contains(got[clusters[0]], "1 server") ||
		!strings.HasSuffix(got[clusters[0]], "unmade") ||
		!strings.HasPrefix(got[clusters[1]], "No server") {
		t.Fatalf("summaries = %v, want the server without a pool and the cluster without any", got)
	}
}

func TestVolumePoolAlertsNameTheWorstServer(t *testing.T) {
	f := newFixture(t)
	e := f.evaluator()
	e.cfg.VolumePoolPercent = 80
	clusters := registerClusters(t, f, 2)
	for i, pools := range []string{
		`[{"server": "full", "name": "data/pool", "size": 100, "used": 80, "promised": 90, "reserve": 10},
		{"server": "fuller", "name": "data/pool", "size": 100, "used": 91, "promised": 99, "reserve": 10},
		{"server": "promised", "name": "data/pool", "size": 100, "used": 0, "promised": 135, "reserve": 10},
		{"server": "unmade", "name": "data/pool", "size": 0, "used": 0, "promised": 5, "reserve": 0}]`,
		`[{"server": "below", "name": "data/pool", "size": 100, "used": 79, "promised": 90, "reserve": 10}]`,
	} {
		f.exec(t, `INSERT INTO cluster_heartbeats (cluster_id, last_heartbeat, health_status, volume_pools)
			VALUES ($1, now(), 'healthy', $2)`, clusters[i], pools)
	}
	for rule, want := range map[string]struct {
		value float64
		worst string
	}{
		"VolumePoolNearFull":     {0.91, "data/pool on fuller, 91% full"},
		"VolumePoolOverpromised": {1.5, "data/pool on promised, 150% promised"},
	} {
		samples := evaluateRule(t, e, rule, time.Now())
		if len(samples) != 1 || samples[0].labels[labelCluster] != clusters[0] || samples[0].value != want.value {
			t.Fatalf("%s = %+v, want one sample of %v for cluster %s", rule, samples, want.value, clusters[0])
		}
		summary := samples[0].summary
		if !strings.Contains(summary, "2 servers") || !strings.HasSuffix(summary, want.worst) {
			t.Errorf("summary = %q, want 2 servers and %q", summary, want.worst)
		}
	}
}

func TestVolumeBackupsOffNeedsAVolumeSomebodyUses(t *testing.T) {
	f := newFixture(t)
	e := f.evaluator()
	cluster := registerClusters(t, f, 1)[0]
	deleted := f.tenant(t, cluster).add(t, "deleted", kindVolume, healthyDisk)
	f.exec(t, "UPDATE resource_environments SET volume_delete_after = now() WHERE resource_id = $1", deleted)
	suspended := f.tenant(t, cluster)
	suspended.add(t, "unpaid", kindVolume, healthyDisk)
	f.exec(t, "UPDATE organizations SET suspended_at = now(), suspension_reason = 'unpaid' WHERE id = $1",
		suspended.org)
	wantOnly(t, evaluateRule(t, e, "VolumeBackupsOff", time.Now()), cluster)

	f.tenant(t, cluster).add(t, "used", kindVolume, healthyDisk)
	wantOnly(t, evaluateRule(t, e, "VolumeBackupsOff", time.Now()), cluster, "holds volumes")
}

func TestAFullObjectStoreThatGoesDownStaysNearFull(t *testing.T) {
	f := newFixture(t)
	e := withClickHouse(t, f)
	e.cfg.ObjectStorePercent = 80
	e.rules = slices.DeleteFunc(e.ruleList(), func(r rule) bool { return r.name != ruleStoreNearFull })
	cluster := registerClusters(t, f, 1)[0]
	start := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	step := func(steps int, ready, free float64) {
		at := start.Add(time.Duration(steps) * testPendingFor)
		storeObjectStore(t, e, cluster, at, map[string]float64{
			metricDesiredPods: 2, metricReadyPods: ready,
			metricStoreSize: 100, metricStoreFree: free,
		})
		if err := e.Evaluate(t.Context(), at); err != nil {
			t.Fatal(err)
		}
	}
	step(0, 2, 10)
	step(1, 2, 10)
	f.assertDelivered(t, "alert.firing")
	step(2, 0, 90)
	step(3, 0, 90)
	step(4, 0, 90)
	f.assertDelivered(t, "alert.firing")
	step(5, 2, 90)
	step(6, 2, 90)
	f.assertDelivered(t, "alert.firing", "alert.resolved")
}

func TestAnObjectStoreWithoutPodMetricsKeepsItsAlert(t *testing.T) {
	f := newFixture(t)
	e := withClickHouse(t, f)
	e.rules = slices.DeleteFunc(e.ruleList(), func(r rule) bool { return r.name != ruleStoreDown })
	cluster := registerClusters(t, f, 1)[0]
	start := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	for steps, metrics := range []map[string]float64{
		{metricDesiredPods: 2, metricReadyPods: 0, metricStoreSize: 100, metricStoreFree: 90},
		{metricDesiredPods: 2, metricReadyPods: 0},
		{},
		{},
		{},
	} {
		at := start.Add(time.Duration(steps) * 2 * testPendingFor)
		storeObjectStore(t, e, cluster, at, metrics)
		if err := e.Evaluate(t.Context(), at); err != nil {
			t.Fatal(err)
		}
	}
	f.assertDelivered(t, "alert.firing")
}

// storeObjectStore writes what the two pods of a cluster's object store and its StatefulSet report.
func storeObjectStore(t *testing.T, e *Evaluator, cluster string, at time.Time, metrics map[string]float64) {
	t.Helper()
	for metric, value := range metrics {
		if !strings.HasPrefix(metric, "k8s.") {
			store(t, e, false, cluster, "loco-object-store-0", metric, at.Add(-5*time.Minute), 0)
			store(t, e, false, cluster, "loco-object-store-0", metric, at, value)
			store(t, e, false, cluster, "loco-object-store-1", metric, at.Add(-time.Minute), value)
			continue
		}
		for name, pods := range map[string]float64{"loco-object-store": value, "other": 0} {
			attrs := systemAttributes(cluster)
			attrs["k8s.statefulset.name"] = name
			if err := e.clickhouse.Conn().Exec(t.Context(),
				"INSERT INTO otel_metrics_gauge (ResourceAttributes, MetricName, TimeUnix, Value) VALUES (?, ?, ?, ?)",
				attrs, metric, at, pods); err != nil {
				t.Fatal(err)
			}
		}
	}
}

const (
	metricReadyPods   = "k8s.statefulset.ready_pods"
	metricDesiredPods = "k8s.statefulset.desired_pods"
	metricStoreSize   = "rustfs_cluster_capacity_usable_total_bytes"
	metricStoreFree   = "rustfs_cluster_capacity_free_bytes"
	ruleStoreDown     = "ObjectStoreDown"
	ruleStoreNearFull = "ObjectStoreNearFull"
	ruleStoreDegraded = "ObjectStoreDegraded"
)

func TestObjectStoreAlerts(t *testing.T) {
	f := newFixture(t)
	e := withClickHouse(t, f)
	e.cfg.ObjectStorePercent = 80
	now := time.Now().UTC().Truncate(time.Second)
	healthy := map[string]float64{
		metricStoreSize: 100, metricStoreFree: 50,
		"rustfs_cluster_health_drives_offline_count": 0, "rustfs_cluster_erasure_set_write_health": 1,
		metricDesiredPods: 2, metricReadyPods: 2,
	}
	for name, test := range map[string]struct {
		change map[string]float64
		rule   string
	}{
		"healthy":         {nil, ""},
		"nearly full":     {map[string]float64{metricStoreFree: 20}, ruleStoreNearFull},
		"no size yet":     {map[string]float64{metricStoreSize: 0}, ""},
		"offline disk":    {map[string]float64{"rustfs_cluster_health_drives_offline_count": 1}, ruleStoreDegraded},
		"missing pod":     {map[string]float64{metricReadyPods: 1}, ruleStoreDegraded},
		"no pod":          {map[string]float64{metricReadyPods: 0}, ruleStoreDown},
		"cannot store":    {map[string]float64{"rustfs_cluster_erasure_set_write_health": 0}, ruleStoreDown},
		"no store at all": {map[string]float64{metricDesiredPods: 0, metricReadyPods: 0}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			cluster := uuid.NewString()
			metrics := maps.Clone(healthy)
			maps.Copy(metrics, test.change)
			storeObjectStore(t, e, cluster, now.Add(-time.Minute), metrics)
			for _, rule := range []string{ruleStoreDown, ruleStoreDegraded, ruleStoreNearFull} {
				found := false
				for _, s := range evaluateRule(t, e, rule, now) {
					found = found || s.labels[labelCluster] == cluster && !s.unknown
				}
				if found != (rule == test.rule) {
					t.Errorf("%s fires = %t", rule, found)
				}
			}
		})
	}
}
