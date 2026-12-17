package bucketstorage

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/limits"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/clickhouse/clickhousetest"
	"github.com/team-loco/loco/internal/clickhouse/migrations"
	"github.com/team-loco/loco/internal/systemtenant"
)

const mib = 1 << 20

type fixture struct {
	pool     *pgxpool.Pool
	store    *chClient.Client
	enforcer *Enforcer
	user     uuid.UUID
	clusters map[string]uuid.UUID
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	database := clickhousetest.New(t, "loco_bucket_storage_")
	if err := migrations.Up(t.Context(), migrations.Config{DSN: database.DSN, Database: database.Name}); err != nil {
		t.Fatal(err)
	}
	store, err := chClient.NewClient(database.DSN, database.Name, 2, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	pool := dbtest.NewPool(t)
	f := &fixture{
		pool:     pool,
		store:    store,
		enforcer: New(pool, store, limits.Defaults()),
		clusters: map[string]uuid.UUID{},
	}
	f.exec(t, `INSERT INTO users (email) VALUES ('owner@example.com') RETURNING id`, &f.user)
	for _, region := range []string{"us-ca-1", "us-tx-1"} {
		dbtest.SeedRegion(t, pool, region)
		var cluster uuid.UUID
		f.exec(t, `INSERT INTO clusters (platforms, name, region, provider, is_active, is_default)
VALUES (ARRAY['linux/amd64'], $1, $1, 'kind', true, false) RETURNING id`, &cluster, region)
		f.clusters[region] = cluster
	}
	return f
}

func (f *fixture) exec(t *testing.T, sql string, into any, args ...any) {
	t.Helper()
	if into == nil {
		if _, err := f.pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return
	}
	if err := f.pool.QueryRow(t.Context(), sql, args...).Scan(into); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (f *fixture) org(t *testing.T, name string) uuid.UUID {
	t.Helper()
	var org uuid.UUID
	f.exec(t, `INSERT INTO organizations (name, created_by) VALUES ($1, $2) RETURNING id`, &org, name, f.user)
	return org
}

// bucket creates a bucket named name in its own workspace of org, placed in region, and returns its resource.
func (f *fixture) bucket(t *testing.T, org uuid.UUID, name, region string) uuid.UUID {
	t.Helper()
	var resource uuid.UUID
	f.exec(t, `
WITH w AS (
    INSERT INTO workspaces (org_id, name, created_by) VALUES ($1, $2, $3) RETURNING id
), e AS (
    INSERT INTO environments (workspace_id, slug, name, created_by)
    SELECT w.id, 'prod', 'prod', $3 FROM w RETURNING id, workspace_id
), r AS (
    INSERT INTO resources (workspace_id, slug, name, type, description, created_by)
    SELECT w.id, $2, $2, 'bucket', '', $3 FROM w RETURNING id, workspace_id
), re AS (
    INSERT INTO resource_environments (resource_id, environment_id, workspace_id, spec, spec_version)
    SELECT r.id, e.id, r.workspace_id, '{}', 1 FROM r, e RETURNING resource_id, environment_id
), b AS (
    INSERT INTO buckets (resource_id, environment_id, bucket_name, access_key_id)
    SELECT resource_id, environment_id, $2, 'key' FROM re
), p AS (
    INSERT INTO placements (resource_id, environment_id, cluster_id, region, applied_revision, desired_spec)
    SELECT resource_id, environment_id, $4, $5, 1, jsonb_build_object('appSpec', jsonb_build_object(
        'type', 'BUCKET', 'bucketSpec', jsonb_build_object('bucketName', $2::text)))
    FROM re
)
SELECT id FROM r`, &resource, org, name, f.user, f.clusters[region], region)
	return resource
}

// report records a size the object store of region reported for bucket age ago.
func (f *fixture) report(t *testing.T, region, bucket string, bytes int64, age time.Duration) {
	t.Helper()
	attributes := map[string]string{
		"loco.workspace.id": systemtenant.WorkspaceID, "loco.region": region, "loco.retention.days": "1",
	}
	if err := f.store.Conn().Exec(t.Context(),
		"INSERT INTO otel_metrics_gauge (ResourceAttributes,Attributes,MetricName,TimeUnix,Value) VALUES (?,?,?,?,?)",
		attributes, map[string]string{chClient.BucketAttribute: bucket}, chClient.BucketUsageMetrics[0],
		time.Now().Add(-age), float64(bytes),
	); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) run(t *testing.T) {
	t.Helper()
	if err := f.enforcer.Run(t.Context()); err != nil {
		t.Fatalf("run: %v", err)
	}
}

// state is the organization's stored count, its uncounted buckets, its decision and the revision of the
// bucket's placement.
type state struct {
	used      int64
	uncounted int32
	paused    bool
	revision  int64
}

func (f *fixture) state(t *testing.T, org, bucket uuid.UUID) state {
	t.Helper()
	var s state
	f.exec(t, `SELECT desired_revision FROM placements WHERE resource_id = $1`, &s.revision, bucket)
	err := f.pool.QueryRow(t.Context(),
		`SELECT used_bytes, uncounted_buckets, writes_paused FROM org_bucket_storage WHERE org_id = $1`, org,
	).Scan(&s.used, &s.uncounted, &s.paused)
	if err != nil {
		t.Fatalf("org %s storage: %v", org, err)
	}
	return s
}

func (f *fixture) setLimit(t *testing.T, org uuid.UUID, gib int32) {
	t.Helper()
	f.exec(t, `INSERT INTO org_limit_overrides (org_id, bucket_storage_gib, reason) VALUES ($1, $2, 'test')
ON CONFLICT (org_id) DO UPDATE SET bucket_storage_gib = EXCLUDED.bucket_storage_gib`, nil, org, gib)
}

func TestOrganizationStorageAcrossRegionsPausesAndResumesEveryBucket(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	full, other := f.org(t, "full"), f.org(t, "other")
	f.setLimit(t, full, 1)
	west := f.bucket(t, full, "west-0a1b2c3d", "us-ca-1")
	east := f.bucket(t, full, "east-0a1b2c3d", "us-tx-1")
	elsewhere := f.bucket(t, other, "elsewhere-0a1b2c3d", "us-ca-1")
	f.report(t, "us-ca-1", "west-0a1b2c3d", 600*mib, 5*time.Minute)
	f.report(t, "us-tx-1", "east-0a1b2c3d", 300*mib, 2*time.Minute)
	f.report(t, "us-tx-1", "east-0a1b2c3d", 600*mib, time.Minute)
	f.report(t, "us-ca-1", "elsewhere-0a1b2c3d", 600*mib, time.Minute)

	f.run(t)
	for _, bucket := range []uuid.UUID{west, east} {
		if got := f.state(t, full, bucket); got != (state{used: 1200 * mib, paused: true, revision: 2}) {
			t.Fatalf("over its 1Gi limit with 1200Mi in two regions: %+v, want paused and placed again", got)
		}
	}
	if got := f.state(t, other, elsewhere); got != (state{used: 600 * mib, revision: 1}) {
		t.Fatalf("another organization: %+v, want counted and left alone", got)
	}

	f.run(t)
	if got := f.state(t, full, west); got.revision != 2 {
		t.Fatalf("a second count that changes nothing placed the bucket again: %+v", got)
	}

	f.report(t, "us-tx-1", "east-0a1b2c3d", 100*mib, 0)
	if err := f.store.Conn().Exec(t.Context(),
		`DELETE FROM bucket_usage WHERE Bucket = 'west-0a1b2c3d'`); err != nil {
		t.Fatal(err)
	}
	f.run(t)
	if got := f.state(t, full, west); got != (state{used: 1200 * mib, uncounted: 1, paused: true, revision: 2}) {
		t.Fatalf("one placed bucket uncounted and the rest under the limit: %+v, want still paused with the "+
			"last complete count", got)
	}

	f.report(t, "us-ca-1", "west-0a1b2c3d", 100*mib, 0)
	f.run(t)
	for _, bucket := range []uuid.UUID{west, east} {
		if got := f.state(t, full, bucket); got != (state{used: 200 * mib, revision: 3}) {
			t.Fatalf("every bucket counted under the limit: %+v, want resumed and placed again", got)
		}
	}
}

func TestADeletedBucketAndAStaleReportDoNotCount(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	org := f.org(t, "org")
	f.setLimit(t, org, 1)
	kept := f.bucket(t, org, "kept-0a1b2c3d", "us-ca-1")
	deleted := f.bucket(t, org, "deleted-0a1b2c3d", "us-ca-1")
	f.report(t, "us-ca-1", "kept-0a1b2c3d", 100*mib, 0)
	f.report(t, "us-ca-1", "kept-0a1b2c3d", 5000*mib, usageWindow+time.Minute)
	f.report(t, "us-ca-1", "deleted-0a1b2c3d", 5000*mib, 0)
	f.exec(t, `DELETE FROM resources WHERE id = $1`, nil, deleted)

	f.run(t)
	if got := f.state(t, org, kept); got != (state{used: 100 * mib, revision: 1}) {
		t.Fatalf("%+v, want only the kept bucket's latest report in the window counted", got)
	}
}

func TestLoweringTheLimitBelowUsagePausesAndRaisingItResumes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	org := f.org(t, "org")
	bucket := f.bucket(t, org, "data-0a1b2c3d", "us-ca-1")
	f.report(t, "us-ca-1", "data-0a1b2c3d", 3<<30, 0)
	f.run(t)
	if got := f.state(t, org, bucket); got.paused {
		t.Fatalf("3Gi under the 1Ti default: %+v, want writes", got)
	}
	f.setLimit(t, org, 2)
	f.run(t)
	if got := f.state(t, org, bucket); !got.paused || got.revision != 2 {
		t.Fatalf("limit lowered to 2Gi below 3Gi stored: %+v, want paused", got)
	}
	f.exec(t, `UPDATE org_limit_overrides SET bucket_storage_gib = NULL WHERE org_id = $1`, nil, org)
	f.run(t)
	if got := f.state(t, org, bucket); got.paused || got.revision != 3 {
		t.Fatalf("back on the 1Ti default: %+v, want resumed", got)
	}
}

func TestAFailedUsageReadChangesNoBucket(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	org := f.org(t, "org")
	f.setLimit(t, org, 1)
	bucket := f.bucket(t, org, "data-0a1b2c3d", "us-ca-1")
	f.report(t, "us-ca-1", "data-0a1b2c3d", 2<<30, 0)
	f.run(t)

	url, requests := clickhousetest.Rejecting(t, 241, "MEMORY_LIMIT_EXCEEDED")
	down, err := chClient.NewClient(url, "default", 1, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(down.Close)
	f.exec(t, `UPDATE org_limit_overrides SET bucket_storage_gib = 100 WHERE org_id = $1`, nil, org)
	if err = New(f.pool, down, limits.Defaults()).Run(t.Context()); err == nil || requests.Load() == 0 {
		t.Fatalf("run against a failing ClickHouse: %v after %d requests, want an error", err, requests.Load())
	}
	if got := f.state(t, org, bucket); got != (state{used: 2 << 30, paused: true, revision: 2}) {
		t.Fatalf("%+v, want the last count and pause kept", got)
	}
}

func TestAnEmptyUsageReadKeepsTheLastCompleteCount(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	org := f.org(t, "org")
	f.setLimit(t, org, 1)
	bucket := f.bucket(t, org, "data-0a1b2c3d", "us-ca-1")
	f.report(t, "us-ca-1", "data-0a1b2c3d", 2<<30, 0)
	f.run(t)
	if err := f.store.Conn().Exec(t.Context(), `TRUNCATE TABLE bucket_usage`); err != nil {
		t.Fatal(err)
	}
	f.run(t)
	if got := f.state(t, org, bucket); got != (state{used: 2 << 30, uncounted: 1, paused: true, revision: 2}) {
		t.Fatalf("%+v, want the 2Gi count and the pause kept, with the bucket uncounted", got)
	}
}

func TestABucketNoClusterServesNeverHoldsItsOrganizationPaused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	org := f.org(t, "org")
	f.setLimit(t, org, 1)
	served := f.bucket(t, org, "served-0a1b2c3d", "us-ca-1")
	never := f.bucket(t, org, "never-0a1b2c3d", "us-tx-1")
	f.exec(t, `UPDATE placements SET applied_revision = 0, apply_failed = true, applied_error = 'refused'
WHERE resource_id = $1`, nil, never)
	f.report(t, "us-ca-1", "served-0a1b2c3d", 2<<30, 0)
	f.run(t)
	if got := f.state(t, org, served); !got.paused {
		t.Fatalf("2Gi against 1Gi: %+v, want paused", got)
	}
	f.report(t, "us-ca-1", "served-0a1b2c3d", 100*mib, 0)
	f.run(t)
	if got := f.state(t, org, served); got != (state{used: 100 * mib, revision: 3}) {
		t.Fatalf("deletes brought the served bucket under while the other's placement never applied: %+v, "+
			"want resumed", got)
	}
	var stillFailed bool
	f.exec(t, `SELECT apply_failed FROM placements WHERE resource_id = $1`, &stillFailed, never)
	if !stillFailed {
		t.Fatal("a new revision cleared the failed placement's state")
	}
}

func TestABucketWhoseLaterRevisionFailedStillHoldsItsOrganizationPaused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	org := f.org(t, "org")
	f.setLimit(t, org, 1)
	counted := f.bucket(t, org, "counted-0a1b2c3d", "us-ca-1")
	failed := f.bucket(t, org, "failed-0a1b2c3d", "us-tx-1")
	f.report(t, "us-ca-1", "counted-0a1b2c3d", 2<<30, 0)
	f.run(t)
	f.exec(t, `UPDATE placements SET apply_failed = true, desired_revision = desired_revision + 1
WHERE resource_id = $1`, nil, failed)
	f.report(t, "us-ca-1", "counted-0a1b2c3d", 100*mib, 0)
	f.run(t)
	if got := f.state(t, org, counted); !got.paused || got.uncounted != 1 {
		t.Fatalf("a bucket that once applied and stores data has no size: %+v, want still paused and uncounted", got)
	}
}

func TestAnHourOnTheCountTakesAMissingBucketsLastKnownSize(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	org := f.org(t, "org")
	f.setLimit(t, org, 1)
	counted := f.bucket(t, org, "counted-0a1b2c3d", "us-ca-1")
	f.bucket(t, org, "silent-0a1b2c3d", "us-tx-1")
	f.report(t, "us-ca-1", "counted-0a1b2c3d", 2<<30, 0)
	f.report(t, "us-tx-1", "silent-0a1b2c3d", 300*mib, usageWindow+time.Minute)
	f.run(t)
	f.report(t, "us-ca-1", "counted-0a1b2c3d", 100*mib, 0)
	f.run(t)
	if got := f.state(t, org, counted); !got.paused || got.uncounted != 1 {
		t.Fatalf("under an hour without the silent bucket's size: %+v, want still paused", got)
	}
	f.exec(t, `UPDATE org_bucket_storage SET uncounted_since = NOW() - INTERVAL '61 minutes' WHERE org_id = $1`,
		nil, org)
	f.run(t)
	if got := f.state(t, org, counted); got != (state{used: 400 * mib, uncounted: 1, revision: 3}) {
		t.Fatalf("an hour on, 100Mi counted and 300Mi last known: %+v, want resumed on 400Mi", got)
	}
}

func TestAnHourOnABucketWithoutAnySizeKeepsItsOrganizationPaused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	org := f.org(t, "org")
	f.setLimit(t, org, 1)
	counted := f.bucket(t, org, "counted-0a1b2c3d", "us-ca-1")
	f.bucket(t, org, "silent-0a1b2c3d", "us-tx-1")
	f.report(t, "us-ca-1", "counted-0a1b2c3d", 2<<30, 0)
	f.run(t)
	f.report(t, "us-ca-1", "counted-0a1b2c3d", 100*mib, 0)
	f.exec(t, `UPDATE org_bucket_storage SET uncounted_since = NOW() - INTERVAL '2 hours' WHERE org_id = $1`, nil, org)
	f.run(t)
	if got := f.state(t, org, counted); !got.paused {
		t.Fatalf("a missing bucket with no last known size: %+v, want still paused", got)
	}
}
