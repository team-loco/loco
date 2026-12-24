package dnsrecords

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
)

const (
	testPlatform    = "linux/amd64"
	testSilentAfter = 90 * time.Second
)

// testCluster is a cluster row: its age orders it, heardAgo dates its last heartbeat.
type testCluster struct {
	region    string
	role      string
	active    bool
	removed   bool
	platform  string
	addresses []string
	age       time.Duration
	heardAgo  time.Duration
}

func insertCluster(t *testing.T, pool *pgxpool.Pool, c testCluster) uuid.UUID {
	t.Helper()
	now := time.Now()
	var removedAt *time.Time
	if c.removed {
		removedAt = &now
	}
	var id uuid.UUID
	if err := pool.QueryRow(t.Context(), `
WITH c AS (
    INSERT INTO clusters (name, region, provider, is_active, is_default, role, domains, object_store,
                          gateway_addresses, platforms, removed_at, created_at)
    VALUES ($1, $2, 'kubernetes', $3, false, $4::cluster_role, ARRAY['apps.test'], true, $5, ARRAY[$6], $7, $8)
    RETURNING id
)
INSERT INTO cluster_heartbeats (cluster_id, last_heartbeat, health_status)
SELECT id, $9, 'healthy' FROM c RETURNING cluster_id`,
		uuid.NewString(), c.region, c.active, c.role, c.addresses, c.platform, removedAt,
		now.Add(-c.age), now.Add(-c.heardAgo),
	).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func runPublisher(t *testing.T, pool *pgxpool.Pool, kube client.Client) {
	t.Helper()
	config := Config{Namespace: testNamespace, Domains: testAllowed}
	if err := NewPublisher(genDb.New(pool), kube, config, testSilentAfter, testPlatform).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func serving(region string, age time.Duration, addresses ...string) testCluster {
	return testCluster{
		region: region, role: "all", active: true, platform: testPlatform, addresses: append([]string{}, addresses...),
		age: age,
	}
}

func TestRunPublishesOnlyTheClustersPlacementsCanReach(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	dbtest.SeedRegion(t, pool, testRegion)
	dbtest.SeedRegion(t, pool, testOtherRegion)
	removed := serving(testRegion, 9*time.Hour, "203.0.113.11")
	removed.removed = true
	paused := serving(testRegion, 8*time.Hour, "203.0.113.12")
	paused.active = false
	buildsOnly := serving(testRegion, 7*time.Hour, "203.0.113.13")
	buildsOnly.role = "builds"
	otherPlatform := serving(testRegion, 6*time.Hour, "203.0.113.14")
	otherPlatform.platform = "linux/arm64"
	silent := serving(testRegion, 5*time.Hour, "203.0.113.15")
	silent.heardAgo = time.Hour
	for _, cluster := range []testCluster{removed, paused, buildsOnly, otherPlatform, silent} {
		insertCluster(t, pool, cluster)
	}
	insertCluster(t, pool, serving(testRegion, 4*time.Hour))
	insertCluster(t, pool, serving(testRegion, 3*time.Hour, testHostname))
	insertCluster(t, pool, serving(testOtherRegion, 2*time.Hour, "203.0.113.5"))

	kube := fakeClient()
	runPublisher(t, pool, kube)
	want := []string{
		testS3Address, "s3.us-nj-1.apps.test", testAppsObject, testBucketObject, "wildcard.s3.us-nj-1.apps.test",
	}
	if got := endpointNames(t, kube); !slices.Equal(got, want) {
		t.Fatalf("objects = %v, want %v", got, want)
	}
	cases := map[string]map[string]any{
		testAppsObject: {dnsNameField: testAppsWildcard, recordTypeField: TypeCNAME, targetsField: []any{testHostname}},
		testBucketObject: {
			dnsNameField:    testBucketWildcard,
			recordTypeField: TypeCNAME,
			targetsField:    []any{testHostname},
		},
		testS3Address: {dnsNameField: testS3Address, recordTypeField: TypeCNAME, targetsField: []any{testHostname}},
		"wildcard.s3.us-nj-1.apps.test": {
			dnsNameField: "*.s3.us-nj-1.apps.test", recordTypeField: TypeA, targetsField: []any{"203.0.113.5"},
		},
	}
	for name, endpoint := range cases {
		if got := endpointsOf(t, kube, name); !reflect.DeepEqual(got, []any{endpoint}) {
			t.Errorf("%s endpoints = %v, want the serving cluster's %v ahead of the paused and silent ones, and "+
				"the removed, builds-only, other-platform and address-less clusters skipped", name, got, endpoint)
		}
	}
}

func TestRunHandsTheWildcardToAServingCluster(t *testing.T) {
	for name, stop := range map[string]string{
		"paused": `UPDATE clusters SET is_active = false WHERE id = $1`,
		"silent": `UPDATE cluster_heartbeats SET last_heartbeat = now() - interval '1 hour' WHERE cluster_id = $1`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := dbtest.NewPool(t)
			dbtest.SeedRegion(t, pool, testRegion)
			first := insertCluster(t, pool, serving(testRegion, 2*time.Hour, testIPFirst))
			insertCluster(t, pool, serving(testRegion, time.Hour, testIPSecond))
			kube := fakeClient()
			runPublisher(t, pool, kube)
			wantTarget(t, kube, testIPFirst)
			if _, err := pool.Exec(t.Context(), stop, first); err != nil {
				t.Fatal(err)
			}
			runPublisher(t, pool, kube)
			wantTarget(t, kube, testIPSecond)
		})
	}
}

func TestRunKeepsTheWildcardOnALoneClusterThatStopsServing(t *testing.T) {
	for name, stop := range map[string]string{
		"paused": `UPDATE clusters SET is_active = false WHERE id = $1`,
		"silent": `UPDATE cluster_heartbeats SET last_heartbeat = now() - interval '1 hour' WHERE cluster_id = $1`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := dbtest.NewPool(t)
			dbtest.SeedRegion(t, pool, testRegion)
			only := insertCluster(t, pool, serving(testRegion, time.Hour, testIPFirst))
			kube := fakeClient()
			runPublisher(t, pool, kube)
			if _, err := pool.Exec(t.Context(), stop, only); err != nil {
				t.Fatal(err)
			}
			runPublisher(t, pool, kube)
			wantTarget(t, kube, testIPFirst)
		})
	}
}

func TestRunDeletesTheRecordsOfARemovedCluster(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	dbtest.SeedRegion(t, pool, testRegion)
	dbtest.SeedRegion(t, pool, testOtherRegion)
	removed := insertCluster(t, pool, serving(testRegion, 2*time.Hour, testIPFirst))
	other := insertCluster(t, pool, serving(testOtherRegion, time.Hour, testIPSecond))
	if _, err := pool.Exec(t.Context(),
		`UPDATE clusters SET domains = ARRAY['other.test'], object_store = false WHERE id = $1`, other,
	); err != nil {
		t.Fatal(err)
	}
	kube := fakeClient()
	runPublisher(t, pool, kube)
	if _, err := pool.Exec(t.Context(), `UPDATE clusters SET removed_at = now() WHERE id = $1`, removed); err != nil {
		t.Fatal(err)
	}
	runPublisher(t, pool, kube)
	if got := endpointNames(t, kube); !slices.Equal(got, []string{"wildcard.other.test"}) {
		t.Fatalf("objects = %v, want only the remaining cluster's wildcard.other.test", got)
	}
}

func TestRunKeepsTheWildcardOnADegradedClusterThatStillReports(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	dbtest.SeedRegion(t, pool, testRegion)
	first := insertCluster(t, pool, serving(testRegion, 2*time.Hour, testIPFirst))
	insertCluster(t, pool, serving(testRegion, time.Hour, testIPSecond))
	if _, err := pool.Exec(t.Context(),
		`UPDATE cluster_heartbeats SET health_status = 'degraded' WHERE cluster_id = $1`, first,
	); err != nil {
		t.Fatal(err)
	}
	kube := fakeClient()
	runPublisher(t, pool, kube)
	wantTarget(t, kube, testIPFirst)
}

func wantTarget(t *testing.T, kube client.Client, target string) {
	t.Helper()
	want := []any{map[string]any{dnsNameField: testAppsWildcard, recordTypeField: TypeA, targetsField: []any{target}}}
	if got := endpointsOf(t, kube, testAppsObject); !reflect.DeepEqual(got, want) {
		t.Fatalf("endpoints = %v, want %v", got, want)
	}
}
