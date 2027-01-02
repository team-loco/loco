package service

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/alerts"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/storagecount"
	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/clickhouse/clickhousetest"
	"github.com/team-loco/loco/internal/clickhouse/migrations"
	"github.com/team-loco/loco/internal/systemtenant"
)

// storageFixture holds two clusters: one with the volumes and the bucket of Acme, one with a volume of Beta.
type storageFixture struct {
	*deployFixture
	server      *StorageAdminServer
	first, next uuid.UUID
}

const (
	firstStorageCluster = "storage-a"
	// upperCaseVolume sorts between the lower-case names.
	upperCaseVolume = "Charlie"
	betaVolume      = "amber"
	acmeBucket      = "bravo"
	acmeVolume      = "delta"
)

const storageClusterSQL = `
INSERT INTO clusters (name, region, provider, is_active, is_default, volumes, volume_backups, volume_backups_since,
  object_store)
SELECT $1, region, 'kind', true, false, true, true, now() - interval '9 days', $2 FROM clusters LIMIT 1
RETURNING id`

// storageItemSQL puts a volume or bucket on a cluster; its problem began $6 hours ago.
const storageItemSQL = `
WITH creator AS (INSERT INTO users (email) VALUES (gen_random_uuid() || '@example.test') RETURNING id),
org AS (INSERT INTO organizations (name) SELECT $1 WHERE NOT EXISTS (SELECT FROM organizations WHERE name = $1)
  RETURNING id),
ws AS (INSERT INTO workspaces (org_id, name, created_by) SELECT org.id, $1 || ' files', creator.id FROM org, creator
  RETURNING id),
found AS (SELECT id FROM ws UNION ALL SELECT w.id FROM workspaces w JOIN organizations o ON o.id = w.org_id
  WHERE o.name = $1),
new_env AS (INSERT INTO environments (workspace_id, slug, name, created_by)
  SELECT ws.id, 'production', 'production', creator.id FROM ws, creator RETURNING id, workspace_id),
env AS (SELECT id, workspace_id FROM new_env UNION ALL SELECT e.id, e.workspace_id FROM environments e
  JOIN found ON found.id = e.workspace_id),
res AS (INSERT INTO resources (workspace_id, slug, partial, name, type, description, created_by)
  SELECT env.workspace_id, lower($2), lower($2), $2, $3::resource_type, '', creator.id FROM env, creator
  RETURNING id, workspace_id),
placed_env AS (INSERT INTO resource_environments (resource_id, environment_id, workspace_id, spec, spec_version)
  SELECT res.id, env.id, res.workspace_id, '{}', 1 FROM res, env),
bucket AS (INSERT INTO buckets (resource_id, environment_id, bucket_name, access_key_id)
  SELECT res.id, env.id, 'b-' || res.id, 'k' FROM res, env WHERE $3 = 'bucket')
INSERT INTO placements (resource_id, environment_id, cluster_id, region, desired_spec, volume_size_gib,
  volume_disk_since, problem_reason, problem_since, rollout)
SELECT res.id, env.id, $4, 'us-ca-1', '{}', $5, CASE WHEN $5::integer > 0 THEN now() - interval '9 days' END,
  CASE WHEN $6::integer > 0 THEN 'volume_not_ready' ELSE '' END, now() - make_interval(hours => $6),
  '{"problem": {"detail": "no space left"}}' FROM res, env
RETURNING resource_id`

func newStorageFixture(t *testing.T) *storageFixture {
	t.Helper()
	f := &storageFixture{deployFixture: newDeployFixture(t)}
	f.server = NewStorageAdminServer(f.pool, f.queries, nil, alerts.Config{
		VolumePoolPercent: 70, ObjectStorePercent: 75,
	})
	for name, id := range map[string]*uuid.UUID{firstStorageCluster: &f.first, "storage-b": &f.next} {
		if err := f.pool.QueryRow(t.Context(), storageClusterSQL, name, name == firstStorageCluster).
			Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	f.add(t, acmeLogin, acmeVolume, "volume", f.first, new(10), 1)
	f.add(t, acmeLogin, upperCaseVolume, "volume", f.first, nil, 4)
	f.add(t, acmeLogin, acmeBucket, "bucket", f.first, nil, 3)
	f.add(t, "Beta", betaVolume, "volume", f.next, new(5), 2)
	f.add(t, "Beta", "healthy", "volume", f.next, new(7), 0)
	return f
}

func (f *storageFixture) add(
	t *testing.T, org, name, kind string, cluster uuid.UUID, size *int, hours int,
) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := f.pool.QueryRow(t.Context(), storageItemSQL, org, name, kind, cluster, size, hours).
		Scan(&id); err != nil {
		t.Fatalf("add %s: %v", name, err)
	}
	return id
}

// problemNames reads every page of the request.
func (f *storageFixture) problemNames(t *testing.T, req *adminv1.ListStorageProblemsRequest) []string {
	t.Helper()
	names := []string{}
	for {
		page, err := f.server.ListStorageProblems(operatorContext(t, genDb.ScopeRead), req)
		if err != nil {
			t.Fatal(err)
		}
		if size := req.GetPageSize(); size > 0 && len(page.GetProblems()) > int(size) {
			t.Fatalf("page of %d problems, want at most %d", len(page.GetProblems()), size)
		}
		for _, problem := range page.GetProblems() {
			names = append(names, problem.GetName())
		}
		if page.GetNextPageToken() == "" {
			return names
		}
		req.PageToken = page.GetNextPageToken()
	}
}

func TestListStorageProblemsSortsAndPages(t *testing.T) {
	t.Parallel()
	f := newStorageFixture(t)
	const byName = adminv1.StorageProblemOrder_STORAGE_PROBLEM_ORDER_NAME
	const byOrg = adminv1.StorageProblemOrder_STORAGE_PROBLEM_ORDER_ORGANIZATION
	for name, test := range map[string]struct {
		order      adminv1.StorageProblemOrder
		descending bool
		want       []string
	}{
		"oldest first": {want: []string{upperCaseVolume, acmeBucket, betaVolume, acmeVolume}},
		"newest first": {descending: true, want: []string{acmeVolume, betaVolume, acmeBucket, upperCaseVolume}},
		"name order":   {order: byName, want: []string{betaVolume, acmeBucket, upperCaseVolume, acmeVolume}},
		"by name down": {
			order: byName, descending: true,
			want: []string{acmeVolume, upperCaseVolume, acmeBucket, betaVolume},
		},
	} {
		for _, size := range []int32{0, 1, 3, 4} {
			got := f.problemNames(t, &adminv1.ListStorageProblemsRequest{
				PageSize: size, OrderBy: test.order, Descending: test.descending,
			})
			if !slices.Equal(got, test.want) {
				t.Errorf("%s in pages of %d = %v, want %v", name, size, got, test.want)
			}
		}
	}
	// The three of Acme have the same key.
	for _, descending := range []bool{false, true} {
		got := f.problemNames(t, &adminv1.ListStorageProblemsRequest{
			PageSize: 1, OrderBy: byOrg, Descending: descending,
		})
		if descending {
			slices.Reverse(got)
		}
		if len(got) != 4 || got[3] != betaVolume {
			t.Fatalf("by organization, descending %t, from Acme to Beta = %v", descending, got)
		}
		slices.Sort(got)
		if want := []string{upperCaseVolume, betaVolume, acmeBucket, acmeVolume}; !slices.Equal(got, want) {
			t.Errorf("by organization, descending %t = %v, want each of %v once", descending, got, want)
		}
	}
}

func TestListStorageProblemsFilters(t *testing.T) {
	t.Parallel()
	f := newStorageFixture(t)
	for name, test := range map[string]struct {
		req  *adminv1.ListStorageProblemsRequest
		want []string
	}{
		"cluster": {&adminv1.ListStorageProblemsRequest{ClusterId: f.next.String()}, []string{betaVolume}},
		"kind": {
			&adminv1.ListStorageProblemsRequest{Kind: adminv1.StorageKind_STORAGE_KIND_BUCKET},
			[]string{acmeBucket},
		},
		"types": {&adminv1.ListStorageProblemsRequest{Types: []adminv1.StorageProblemType{
			adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_BUCKET_NOT_READY,
			adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_VOLUME_NOT_CREATED,
		}}, []string{upperCaseVolume, acmeBucket}},
		"part of a name":     {&adminv1.ListStorageProblemsRequest{Query: "HARL"}, []string{upperCaseVolume}},
		"an organization":    {&adminv1.ListStorageProblemsRequest{Query: "beta"}, []string{betaVolume}},
		"no pattern in text": {&adminv1.ListStorageProblemsRequest{Query: "%"}, []string{}},
	} {
		test.req.IncludeTotalCount = true
		page, err := f.server.ListStorageProblems(operatorContext(t, genDb.ScopeRead), test.req)
		if err != nil {
			t.Fatal(err)
		}
		if got := f.problemNames(t, test.req); !slices.Equal(got, test.want) {
			t.Errorf("%s = %v, want %v", name, got, test.want)
		}
		if int(page.GetTotalCount()) != len(test.want) {
			t.Errorf("%s counts %d, want %d", name, page.GetTotalCount(), len(test.want))
		}
	}
	page, err := f.server.ListStorageProblems(operatorContext(t, genDb.ScopeRead),
		&adminv1.ListStorageProblemsRequest{Query: acmeVolume})
	if err != nil {
		t.Fatal(err)
	}
	problem := page.GetProblems()[0]
	if problem.GetType() != adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_VOLUME_NOT_UPDATED ||
		problem.GetKind() != adminv1.StorageKind_STORAGE_KIND_VOLUME || problem.GetOrgName() != acmeLogin ||
		problem.GetWorkspaceName() != acmeLogin+" files" || problem.GetEnvironmentName() != defaultEnvironmentName ||
		problem.GetClusterName() != firstStorageCluster || problem.GetDetail() != "no space left" {
		t.Errorf("problem = %v", problem)
	}
}

func TestListStorageProblemsRefusesATokenOfAnotherOrder(t *testing.T) {
	t.Parallel()
	f := newStorageFixture(t)
	reader := operatorContext(t, genDb.ScopeRead)
	page, err := f.server.ListStorageProblems(reader, &adminv1.ListStorageProblemsRequest{PageSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	for name, req := range map[string]*adminv1.ListStorageProblemsRequest{
		"other direction": {PageToken: page.GetNextPageToken(), Descending: true},
		"other order": {
			PageToken: page.GetNextPageToken(), OrderBy: adminv1.StorageProblemOrder_STORAGE_PROBLEM_ORDER_NAME,
		},
		"no token": {PageToken: "nonsense"},
	} {
		if _, err = f.server.ListStorageProblems(reader, req); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s = %v, want INVALID_ARGUMENT", name, err)
		}
	}
}

func TestListClusterStorageCountsEachCluster(t *testing.T) {
	t.Parallel()
	f := newStorageFixture(t)
	failing := f.add(t, acmeLogin, "failing", "volume", f.first, new(1), 0)
	overdue := f.add(t, acmeLogin, "overdue", "volume", f.first, new(1), 0)
	if _, err := f.pool.Exec(t.Context(), `
		UPDATE placements SET last_daily_backup_at = now() - interval '3 days',
			backup_failing_since = CASE WHEN resource_id = $1 THEN now() END
		WHERE resource_id IN ($1, $2)`, failing, overdue); err != nil {
		t.Fatal(err)
	}
	// The first cluster's only count failed, and the other was never tried.
	if err := f.queries.SaveStorageCountFailure(t.Context(), f.first); err != nil {
		t.Fatal(err)
	}
	reader := operatorContext(t, genDb.ScopeRead)
	response, err := f.server.ListClusterStorage(reader, &adminv1.ListClusterStorageRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, cluster := range response.GetClusters() {
		if cluster.GetCountedAt() != nil || cluster.GetVolumeCount() != 0 {
			t.Errorf("before the first count: %v, want no time and no volumes", cluster)
		}
	}
	// The second count replaces the first.
	for range 2 {
		if err = storagecount.New(f.queries).Run(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if response, err = f.server.ListClusterStorage(reader, &adminv1.ListClusterStorageRequest{}); err != nil {
		t.Fatal(err)
	}
	if !response.GetObjectStoreMetricsUnavailable() {
		t.Errorf("response = %v, want no object store metrics", response)
	}
	clusters := map[string]*adminv1.ClusterStorage{}
	for _, cluster := range response.GetClusters() {
		clusters[cluster.GetClusterId()] = cluster
	}
	first, next := clusters[f.first.String()], clusters[f.next.String()]
	if age := time.Since(first.GetCountedAt().AsTime()); age > time.Minute {
		t.Errorf("counted %v ago", age)
	}
	if first.GetVolumeCount() != 3 || first.GetVolumeBytes() != 12<<30 || first.GetFailingBackupCount() != 1 ||
		first.GetOverdueBackupCount() != 1 || first.GetProblemCount() != 5 || first.GetBucketCount() != 1 ||
		first.GetObjectStore() == nil {
		t.Errorf("first cluster = %v", first)
	}
	if next.GetVolumeCount() != 2 || next.GetVolumeBytes() != 12<<30 || next.GetProblemCount() != 1 ||
		next.GetObjectStore() != nil {
		t.Errorf("second cluster = %v", next)
	}
}

func TestStorageOfASilentClusterSaysSinceWhen(t *testing.T) {
	t.Parallel()
	f := newStorageFixture(t)
	heard := time.Now().Add(-time.Hour).Truncate(time.Second)
	if _, err := f.pool.Exec(t.Context(), `
		INSERT INTO cluster_heartbeats (cluster_id, last_heartbeat, health_status, silent_since)
		VALUES ($1, $3, 'healthy', $3), ($2, now(), 'healthy', NULL)`, f.first, f.next, heard); err != nil {
		t.Fatal(err)
	}
	reader := operatorContext(t, genDb.ScopeRead)
	page, err := f.server.ListStorageProblems(reader, &adminv1.ListStorageProblemsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range page.GetProblems() {
		silent := problem.GetClusterId() == f.first.String()
		if got := problem.GetClusterSilentSince(); silent != (got != nil) || silent && !got.AsTime().Equal(heard) {
			t.Errorf("%s: silent since %v, want %t", problem.GetName(), got, silent)
		}
	}
	totals, err := f.server.ListClusterStorage(reader, &adminv1.ListClusterStorageRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, cluster := range totals.GetClusters() {
		silent := cluster.GetClusterId() == f.first.String()
		if got := cluster.GetSilentSince(); silent != (got != nil) || silent && !got.AsTime().Equal(heard) {
			t.Errorf("%s: silent since %v, want %t", cluster.GetClusterName(), got, silent)
		}
	}
}

func TestClusterVolumePoolsSayWhatIsWrong(t *testing.T) {
	t.Parallel()
	f := newStorageFixture(t)
	if _, err := f.pool.Exec(t.Context(), `
		INSERT INTO cluster_heartbeats (cluster_id, last_heartbeat, health_status, volume_pools)
		VALUES ($1, now(), 'healthy', $2)`, f.first, `[
		{"server": "fine", "name": "p", "size": 100, "used": 69, "promised": 90, "reserve": 10},
		{"server": "full", "name": "p", "size": 100, "used": 70, "promised": 90, "reserve": 10},
		{"server": "promised", "name": "p", "size": 100, "used": 1, "promised": 91, "reserve": 10},
		{"server": "unmade", "name": "p", "size": 0, "used": 0, "promised": 5, "reserve": 0}]`); err != nil {
		t.Fatal(err)
	}
	response, err := f.server.ListClusterStorage(operatorContext(t, genDb.ScopeRead),
		&adminv1.ListClusterStorageRequest{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][2]bool{}
	for _, cluster := range response.GetClusters() {
		for _, pool := range cluster.GetVolumePools() {
			got[pool.GetPool().GetServer()] = [2]bool{pool.GetNearFull(), pool.GetOverpromised()}
		}
	}
	want := map[string][2]bool{"fine": {}, "full": {true, false}, "promised": {false, true}, "unmade": {}}
	if !maps.Equal(got, want) {
		t.Errorf("near full and overpromised = %v, want %v", got, want)
	}
}

// warningsOf is a cluster's warnings as the count of each type.
func warningsOf(warnings []*adminv1.ClusterStorageWarning) map[adminv1.ClusterStorageWarningType]int32 {
	counts := map[adminv1.ClusterStorageWarningType]int32{}
	for _, warning := range warnings {
		counts[warning.GetType()] = warning.GetCount()
	}
	return counts
}

func TestClusterStorageWarnings(t *testing.T) {
	t.Parallel()
	f := newStorageFixture(t)
	const fine = `{"server": "a", "name": "p", "size": 100, "used": 1, "promised": 1, "reserve": 10}`
	countedAt := map[string]string{"count stale": "11 minutes", "count recent": "9 minutes"}
	tests := map[string]struct {
		pools   any
		backups bool
		volume  bool
		want    map[adminv1.ClusterStorageWarningType]int32
		first   string
	}{
		"all fine":            {"[" + fine + "]", true, true, nil, "a"},
		"no pools to share":   {nil, true, true, nil, ""},
		"backups off, unused": {nil, false, false, nil, ""},
		"backups off": {
			nil,
			false,
			true,
			map[adminv1.ClusterStorageWarningType]int32{warningBackupsOff: 1},
			"",
		},
		"count stale":  {nil, true, true, map[adminv1.ClusterStorageWarningType]int32{warningCountStale: 1}, ""},
		"count recent": {nil, true, true, nil, ""},
		"near full": {
			"[" + fine + `, {"server": "b", "name": "p", "size": 100, "used": 70, "promised": 1, "reserve": 10},
			{"server": "b", "name": "q", "size": 100, "used": 99, "promised": 1, "reserve": 10}]`,
			true, true, map[adminv1.ClusterStorageWarningType]int32{warningPoolNearFull: 1}, "b",
		},
		"overpromised": {
			"[" + fine + `, {"server": "b", "name": "p", "size": 100, "used": 1, "promised": 91, "reserve": 10}]`,
			true, true, map[adminv1.ClusterStorageWarningType]int32{warningPoolOverpromised: 1}, "b",
		},
		"two without a pool": {
			"[" + fine + `, {"server": "b", "name": "p", "size": 0}, {"server": "c", "name": "p", "size": 0}]`,
			true, true, map[adminv1.ClusterStorageWarningType]int32{warningPoolMissing: 2}, "b",
		},
		"no server for a pool": {
			"[]", true, true, map[adminv1.ClusterStorageWarningType]int32{warningPoolMissing: 0}, "",
		},
	}
	for name, test := range tests {
		var cluster uuid.UUID
		if err := f.pool.QueryRow(t.Context(), storageClusterSQL, name, false).Scan(&cluster); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pool.Exec(t.Context(), `
			WITH backups AS (UPDATE clusters SET volume_backups = $2 WHERE id = $1)
			INSERT INTO cluster_heartbeats (cluster_id, last_heartbeat, health_status, volume_pools)
			VALUES ($1, now(), 'healthy', $3)`, cluster, test.backups, test.pools); err != nil {
			t.Fatal(err)
		}
		if test.volume {
			f.add(t, acmeLogin, "on-"+strings.ReplaceAll(name, " ", "-"), "volume", cluster, new(1), 0)
		}
	}
	if err := storagecount.New(f.queries).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	for name, age := range countedAt {
		if _, err := f.pool.Exec(t.Context(), `
			UPDATE cluster_storage SET counted_at = now() - $2::interval
			WHERE cluster_id = (SELECT id FROM clusters WHERE name = $1)`, name, age); err != nil {
			t.Fatal(err)
		}
	}
	response, err := f.server.ListClusterStorage(operatorContext(t, genDb.ScopeRead),
		&adminv1.ListClusterStorageRequest{})
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, cluster := range response.GetClusters() {
		test, ok := tests[cluster.GetClusterName()]
		if !ok {
			continue
		}
		seen++
		if got := warningsOf(cluster.GetWarnings()); !maps.Equal(got, test.want) {
			t.Errorf("%s: warnings = %v, want %v", cluster.GetClusterName(), got, test.want)
		}
		if test.first != "" && cluster.GetVolumePools()[0].GetPool().GetServer() != test.first {
			t.Errorf("%s: pools = %v, want %s first", cluster.GetClusterName(), cluster.GetVolumePools(), test.first)
		}
	}
	if seen != len(tests) {
		t.Errorf("saw %d of %d clusters", seen, len(tests))
	}
}

func TestObjectStoreWarnings(t *testing.T) {
	t.Parallel()
	s := &StorageAdminServer{thresholds: alerts.Config{ObjectStorePercent: 75}}
	for name, test := range map[string]struct {
		store chClient.ObjectStore
		want  map[adminv1.ClusterStorageWarningType]int32
	}{
		"all fine": {chClient.ObjectStore{DesiredPods: 4, ReadyPods: 4, SizeBytes: 100, UsedBytes: 74}, nil},
		"unknown":  {chClient.ObjectStore{}, nil},
		"down": {
			chClient.ObjectStore{DesiredPods: 4, SizeBytes: 100, UsedBytes: 99},
			map[adminv1.ClusterStorageWarningType]int32{warningStoreDown: 1},
		},
		"a pod short": {
			chClient.ObjectStore{DesiredPods: 4, ReadyPods: 3, SizeBytes: 100},
			map[adminv1.ClusterStorageWarningType]int32{warningStoreDegraded: 1},
		},
		"near full": {
			chClient.ObjectStore{DesiredPods: 4, ReadyPods: 4, SizeBytes: 100, UsedBytes: 75},
			map[adminv1.ClusterStorageWarningType]int32{warningStoreNearFull: 1},
		},
		"no recent pods": {chClient.ObjectStore{OfflineDisks: 1, SizeBytes: 100, UsedBytes: 74}, nil},
	} {
		if got := warningsOf(s.objectStoreWarnings(test.store)); !maps.Equal(got, test.want) {
			t.Errorf("%s: warnings = %v, want %v", name, got, test.want)
		}
	}
}

// TestEveryStorageProblemHasAType builds each problem the view can return.
func TestEveryStorageProblemHasAType(t *testing.T) {
	t.Parallel()
	f := newStorageFixture(t)
	if _, err := f.pool.Exec(t.Context(), "UPDATE placements SET problem_reason = ''"); err != nil {
		t.Fatal(err)
	}
	const volume = "volume"
	for name, test := range map[string]struct {
		set  string
		want adminv1.StorageProblemType
	}{
		"lost": {
			"UPDATE placements SET volume_size_gib = NULL, problem_reason = 'volume_not_ready' WHERE resource_id = $1",
			adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_VOLUME_LOST,
		},
		"uncreated": {
			`UPDATE placements SET volume_size_gib = NULL, volume_disk_since = NULL, problem_reason = 'volume_not_ready'
			WHERE resource_id = $1`,
			adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_VOLUME_NOT_CREATED,
		},
		"ungrown": {
			"UPDATE placements SET problem_reason = 'volume_not_ready' WHERE resource_id = $1",
			adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_VOLUME_NOT_UPDATED,
		},
		"unrestored": {
			`WITH spec AS (UPDATE resource_environments SET spec = '{"restoreFrom": {}}' WHERE resource_id = $1)
			UPDATE placements SET volume_size_gib = NULL, volume_disk_since = NULL, problem_reason = 'volume_not_ready'
			WHERE resource_id = $1`,
			adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_RESTORE_FAILED,
		},
		"failing": {
			"UPDATE placements SET backup_failing_since = now() WHERE resource_id = $1",
			adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_BACKUP_FAILED,
		},
		"overdue": {
			"UPDATE placements SET last_daily_backup_at = now() - interval '3 days' WHERE resource_id = $1",
			adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_BACKUP_OVERDUE,
		},
		"unreachable": {
			`WITH service AS (
			  INSERT INTO resources (workspace_id, slug, partial, name, type, description, created_by)
			  SELECT workspace_id, 'web', 'web', 'web', 'service', '', created_by FROM resources WHERE id = $1
			  RETURNING id, workspace_id),
			env AS (INSERT INTO resource_environments (resource_id, environment_id, workspace_id, spec, spec_version)
			  SELECT s.id, p.environment_id, s.workspace_id, '{}', 1 FROM service s, placements p WHERE p.resource_id = $1),
			mount AS (INSERT INTO volume_mounts (resource_id, environment_id, volume_id)
			  SELECT s.id, p.environment_id, $1 FROM service s, placements p WHERE p.resource_id = $1)
			INSERT INTO placements (resource_id, environment_id, cluster_id, region, desired_spec, problem_reason,
			  problem_since)
			SELECT s.id, p.environment_id, p.cluster_id, p.region, '{}', 'unschedulable', now()
			FROM service s, placements p WHERE p.resource_id = $1`,
			adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_VOLUME_UNREACHABLE,
		},
	} {
		id := f.add(t, "Gamma", name, volume, f.first, new(1), 0)
		if _, err := f.pool.Exec(t.Context(), test.set, id); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		page, err := f.server.ListStorageProblems(operatorContext(t, genDb.ScopeRead),
			&adminv1.ListStorageProblemsRequest{Query: name, Types: []adminv1.StorageProblemType{test.want}})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.GetProblems()) != 1 || page.GetProblems()[0].GetResourceId() != id.String() ||
			page.GetProblems()[0].GetMessage() == "" {
			t.Errorf("%s with type %v = %v", name, test.want, page.GetProblems())
		}
	}
	var view string
	if err := f.pool.QueryRow(t.Context(), "SELECT pg_get_viewdef('storage_problems')").Scan(&view); err != nil {
		t.Fatal(err)
	}
	returned := map[string]bool{}
	for _, match := range regexp.MustCompile("(?:THEN|ELSE|SELECT) '([a-z_]+)'::text").FindAllStringSubmatch(view, -1) {
		returned[match[1]] = true
		if storageProblemTypes[match[1]].message == "" {
			t.Errorf("the view returns %s, which has no API type", match[1])
		}
	}
	if len(returned) != len(storageProblemTypes) {
		t.Errorf("the view returns %v, want the %d problems with an API type", returned, len(storageProblemTypes))
	}
}

func TestClusterStorageReadsTheObjectStoresMetrics(t *testing.T) {
	t.Parallel()
	f := newStorageFixture(t)
	db := clickhousetest.New(t, "storage_admin_")
	if err := migrations.Up(t.Context(), migrations.Config{DSN: db.DSN, Database: db.Name}); err != nil {
		t.Fatal(err)
	}
	client, err := chClient.NewClient(db.DSN, db.Name, 2, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	f.server.clickhouse = client
	if err = storagecount.New(f.queries).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	for metric, value := range map[string]float64{
		"rustfs_cluster_capacity_usable_total_bytes": 100, "rustfs_cluster_capacity_free_bytes": 25,
		"rustfs_cluster_health_drives_offline_count": 1,
		"k8s.statefulset.desired_pods":               4, "k8s.statefulset.ready_pods": 3,
	} {
		if err = client.Conn().Exec(t.Context(),
			"INSERT INTO otel_metrics_gauge (ResourceAttributes, MetricName, TimeUnix, Value) VALUES (?, ?, ?, ?)",
			map[string]string{
				workspaceAttribute: systemtenant.WorkspaceID,
				syncClusterIDAttr:  f.first.String(), "loco.retention.days": "30",
				"k8s.statefulset.name": "loco-object-store",
			}, metric, now, value); err != nil {
			t.Fatal(err)
		}
	}
	read := func() (*adminv1.ListClusterStorageResponse, *adminv1.ClusterStorage) {
		response, listErr := f.server.ListClusterStorage(operatorContext(t, genDb.ScopeRead),
			&adminv1.ListClusterStorageRequest{})
		if listErr != nil {
			t.Fatal(listErr)
		}
		for _, cluster := range response.GetClusters() {
			if cluster.GetClusterId() == f.first.String() {
				return response, cluster
			}
		}
		t.Fatal("the first cluster is missing")
		return nil, nil
	}
	response, cluster := read()
	want := &adminv1.ObjectStore{
		State:     adminv1.ObjectStoreState_OBJECT_STORE_STATE_DEGRADED,
		SizeBytes: new(int64(100)), UsedBytes: new(int64(75)), OfflineDiskCount: new(int32(1)),
		ReadyPodCount: 3, DesiredPodCount: 4, NearFull: true, MeasuredAt: timestamppb.New(now),
	}
	if response.GetObjectStoreMetricsUnavailable() || !proto.Equal(cluster.GetObjectStore(), want) {
		t.Errorf("object store = %v, want %v", cluster.GetObjectStore(), want)
	}
	wantWarnings := map[adminv1.ClusterStorageWarningType]int32{warningStoreDegraded: 1, warningStoreNearFull: 1}
	if got := warningsOf(cluster.GetWarnings()); !maps.Equal(got, wantWarnings) {
		t.Errorf("warnings = %v, want %v", got, wantWarnings)
	}

	client.Close()
	response, cluster = read()
	if !response.GetObjectStoreMetricsUnavailable() || cluster.GetVolumeCount() != 1 ||
		cluster.GetObjectStore().GetState() != adminv1.ObjectStoreState_OBJECT_STORE_STATE_UNSPECIFIED {
		t.Errorf("without ClickHouse = %v, want the totals and no object store state", response)
	}
}

func TestStorageAdminNeedsSystemRead(t *testing.T) {
	t.Parallel()
	f := newStorageFixture(t)
	orgAdmin := secretAuthzContext(t, genDb.EntityScope{
		EntityType: genDb.EntityTypeOrganization, EntityID: uuid.New(), Scope: genDb.ScopeAdmin,
	})
	for name, call := range map[string]func(context.Context) error{
		"problems": func(ctx context.Context) error {
			_, err := f.server.ListStorageProblems(ctx, &adminv1.ListStorageProblemsRequest{})
			return err
		},
		"clusters": func(ctx context.Context) error {
			_, err := f.server.ListClusterStorage(ctx, &adminv1.ListClusterStorageRequest{})
			return err
		},
	} {
		if err := call(operatorContext(t, genDb.ScopeRead)); err != nil {
			t.Errorf("%s for an installation reader: %v", name, err)
		}
		wantCode(t, call(orgAdmin), connect.CodePermissionDenied)
	}
}
