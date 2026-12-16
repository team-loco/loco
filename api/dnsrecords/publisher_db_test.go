package dnsrecords

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
)

func TestRunPublishesTheRecordsOfTheClustersThatServeApps(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	dbtest.SeedRegion(t, pool, testRegion)
	dbtest.SeedRegion(t, pool, testOtherRegion)
	start := time.Now().Add(-time.Hour)
	insert := func(name, region, role string, objectStore bool, addresses []string, removed bool) {
		t.Helper()
		var removedAt *time.Time
		if removed {
			removedAt = &start
		}
		created := start.Add(time.Duration(len(name)) * time.Minute)
		if _, err := pool.Exec(t.Context(), `
INSERT INTO clusters (name, region, provider, is_active, is_default, role, domains, object_store,
                      gateway_addresses, removed_at, created_at)
VALUES ($1, $2, 'kubernetes', true, false, $3::cluster_role, ARRAY['apps.test'], $4, $5, $6, $7)`,
			name, region, role, objectStore, addresses, removedAt, created,
		); err != nil {
			t.Fatal(err)
		}
	}
	// Names grow with age order: a shorter name was created earlier.
	insert("a", testRegion, "all", true, []string{testIPOldest}, true)
	insert("bb", testRegion, "builds", true, []string{testIPNewer}, false)
	insert("ccc", testRegion, "apps", true, []string{}, false)
	insert("dddd", testRegion, "apps", true, []string{testHostname}, false)
	insert("eeeee", testOtherRegion, "all", true, []string{"203.0.113.5"}, false)

	kube := fakeClient()
	if err := NewPublisher(genDb.New(pool), kube, testNamespace).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []string{testAppsObject, testBucketObject, "wildcard.s3.us-nj-1.apps.test"}
	if got := endpointNames(t, kube); !slices.Equal(got, want) {
		t.Fatalf("objects = %v, want %v", got, want)
	}
	cases := map[string]map[string]any{
		testAppsObject: {dnsNameField: testAppsWildcard, recordTypeField: "CNAME", targetsField: []any{testHostname}},
		"wildcard.s3.us-nj-1.apps.test": {
			dnsNameField: "*.s3.us-nj-1.apps.test", recordTypeField: "A", targetsField: []any{"203.0.113.5"},
		},
	}
	for name, endpoint := range cases {
		if got := endpointsOf(t, kube, name); !reflect.DeepEqual(got, []any{endpoint}) {
			t.Errorf("%s endpoints = %v, want the removed, builds-only and address-less clusters skipped: %v",
				name, got, endpoint)
		}
	}
}
