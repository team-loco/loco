package sweepers

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/buildsource"
	"github.com/team-loco/loco/api/pkg/sourcebucket/sourcebuckettest"
	"github.com/team-loco/loco/api/service"
)

const (
	testOrphanCount    = 1200
	testOrphanAge      = 48 * time.Hour
	testRecentAge      = time.Hour
	testSweepSkew      = time.Minute
	testSweepDeadline  = 10 * time.Second
	testDeleteFailures = 1
)

var (
	testSourceSweep = SourceSweepConfig{
		Interval:       10 * time.Minute,
		UploadGrace:    time.Hour,
		OrphanMinAge:   24 * time.Hour,
		BuildBatch:     100,
		OrphanPageSize: 1000,
		OrphanMaxPages: 5,
	}
)

type sweepFixture struct {
	*fixture
	bucket  *sourcebuckettest.Bucket
	sweeper *SourceSweeper
}

func newSweepFixture(t *testing.T) *sweepFixture {
	t.Helper()
	f := newFixture(t)
	bucket := sourcebuckettest.New()
	sweeper := NewSourceSweeper(f.pool, f.queries, bucket, testSourceSweep, service.FinishBuildDeployments)
	return &sweepFixture{fixture: f, bucket: bucket, sweeper: sweeper}
}

func (f *sweepFixture) sweep(t *testing.T) SourceSweepResult {
	t.Helper()
	result, err := f.sweeper.Sweep(f.ctx)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	return result
}

// upload puts the build's source in the bucket.
func (f *sweepFixture) upload(id uuid.UUID) {
	f.bucket.UploadAt(buildsource.Key(id), time.Now())
}

// queued is a started build whose source is uploaded.
func (f *sweepFixture) queued(t *testing.T) uuid.UUID {
	t.Helper()
	id := f.insertBuild(t, genDb.BuildStatusQueued)
	f.upload(id)
	return id
}

// canceledWithFailingDeletes is a canceled build whose source delete fails the given number of times.
func (f *sweepFixture) canceledWithFailingDeletes(t *testing.T, failures int) uuid.UUID {
	t.Helper()
	id := f.insertBuild(t, genDb.BuildStatusCanceled)
	f.upload(id)
	f.bucket.FailDeletes(buildsource.Key(id), failures)
	return id
}

// buildingDeployment inserts a deployment waiting for build, with one pending placement.
func (f *sweepFixture) buildingDeployment(t *testing.T, build uuid.UUID) uuid.UUID {
	t.Helper()
	spec := fmt.Sprintf(`{"build":{"type":"dockerfile","buildId":%q},"regions":{"us-ca-1":{"minReplicas":1}}}`, build)
	var id uuid.UUID
	err := f.pool.QueryRow(f.ctx, `
WITH d AS (
    INSERT INTO deployment_requests (requested_by_audit_id, resource_id, trigger, spec, spec_version,
    environment_id, build_id) VALUES ($5, $1, 'deploy', $3, 1, $4, $6)
    RETURNING id
), dp AS (
    INSERT INTO placements(resource_id,environment_id,cluster_id,region,pending_deployment_id,
    desired_revision) SELECT $1,$4,$2,'us-ca-1',id,0 FROM d
)
SELECT id FROM d`, f.resourceID, f.clusterID, []byte(spec), f.envID, f.requestedBy, build).Scan(&id)
	if err != nil {
		t.Fatalf("insert deployment: %v", err)
	}
	return id
}

func (f *sweepFixture) sourceDeleted(t *testing.T, id uuid.UUID) bool {
	t.Helper()
	return f.build(t, id).SourceDeletedAt != nil
}

func (f *sweepFixture) wantFailureEvent(t *testing.T, id uuid.UUID, message, reason string) {
	t.Helper()
	var count int
	err := f.pool.QueryRow(f.ctx, `
SELECT count(*) FROM events
WHERE subject_id = $1 AND type = $2 AND message = $3 AND reason = $4 AND producer_type = 'scheduler'`,
		id, events.BuildFailed, message, reason).Scan(&count)
	if err != nil {
		t.Fatalf("count build events: %v", err)
	}
	if count != 1 {
		t.Fatalf("build %s has %d %s events from the scheduler with message %q and reason %s, want 1",
			id, count, events.BuildFailed, message, reason)
	}
}

func TestSweepExpiresAbandonedUploads(t *testing.T) {
	t.Parallel()
	f := newSweepFixture(t)

	queuedID := f.queued(t)
	waitingID := f.insertBuild(t, genDb.BuildStatusAwaitingUpload)
	uploadedID := f.insertBuild(t, genDb.BuildStatusAwaitingUpload)
	f.upload(uploadedID)
	deploymentID := f.buildingDeployment(t, waitingID)

	expiry := buildsource.UploadURLTTL + testSourceSweep.UploadGrace
	start := time.Now()
	f.sweeper.now = func() time.Time { return start.Add(expiry - testSweepSkew) }
	if result := f.sweep(t); result.Expired != 0 {
		t.Fatalf("expired %d builds inside the grace period, want 0", result.Expired)
	}
	wantStatus(t, f.build(t, waitingID), genDb.BuildStatusAwaitingUpload)

	f.sweeper.now = func() time.Time { return start.Add(expiry + testSweepSkew) }
	result := f.sweep(t)
	if result.Expired != 2 {
		t.Fatalf("expired %d builds, want 2", result.Expired)
	}
	if result := f.sweep(t); result.Expired != 0 {
		t.Fatalf("expired %d builds on retry, want 0", result.Expired)
	}
	var producer string
	if err := f.pool.QueryRow(f.ctx, `SELECT producer_type FROM events WHERE subject_id = $1 AND type = $2`,
		deploymentID, events.DeploymentFailed).Scan(&producer); err != nil {
		t.Fatalf("deployment.failed of the waiting deployment: %v", err)
	}
	if producer != string(genDb.ProducerTypeScheduler) {
		t.Fatalf("deployment.failed producer = %s, want scheduler", producer)
	}
	for _, id := range []uuid.UUID{waitingID, uploadedID} {
		f.wantFailureEvent(t, id, sourceUploadExpired, events.BuildFailureUploadExpired)
		build := f.build(t, id)
		wantStatus(t, build, genDb.BuildStatusFailed)
		if build.Message != sourceUploadExpired {
			t.Fatalf("build %s message = %q, want %q", id, build.Message, sourceUploadExpired)
		}
		if build.FinishedAt == nil {
			t.Fatalf("build %s has no finished_at", id)
		}
		if !f.sourceDeleted(t, id) {
			t.Fatalf("build %s source not marked deleted", id)
		}
	}
	uploadedKey := buildsource.Key(uploadedID)
	if f.bucket.Has(uploadedKey) {
		t.Fatal("the expired build's uploaded source is still in the bucket")
	}

	wantStatus(t, f.build(t, queuedID), genDb.BuildStatusQueued)
	queuedKey := buildsource.Key(queuedID)
	if !f.bucket.Has(queuedKey) {
		t.Fatal("the queued build's source was deleted")
	}
	if f.sourceDeleted(t, queuedID) {
		t.Fatal("the queued build's source is marked deleted")
	}
}

func TestSweepKeepsABuildRequestedLongBeforeItWasRecorded(t *testing.T) {
	t.Parallel()
	f := newSweepFixture(t)
	id := f.insertBuild(t, genDb.BuildStatusAwaitingUpload)
	const age = "UPDATE builds SET created_at = NOW() - interval '1 day' WHERE id = $1"
	if _, err := f.pool.Exec(f.ctx, age, id); err != nil {
		t.Fatal(err)
	}
	if result := f.sweep(t); result.Expired != 0 {
		t.Fatalf("expired %d builds, want none: the build was recorded a moment ago", result.Expired)
	}
	wantStatus(t, f.build(t, id), genDb.BuildStatusAwaitingUpload)
}

func TestSweepExpiresAGitHubBuildAsAnUnfinishedDownload(t *testing.T) {
	t.Parallel()
	f := newSweepFixture(t)
	id := f.insertBuild(t, genDb.BuildStatusAwaitingUpload)
	if _, err := f.pool.Exec(
		f.ctx,
		"UPDATE builds SET source_type = $2 WHERE id = $1",
		id,
		buildsource.TypeGitHub,
	); err != nil {
		t.Fatal(err)
	}
	f.sweeper.now = func() time.Time {
		return time.Now().Add(buildsource.UploadURLTTL + testSourceSweep.UploadGrace + testSweepSkew)
	}
	if result := f.sweep(t); result.Expired != 1 {
		t.Fatalf("expired %d builds, want 1", result.Expired)
	}
	if build := f.build(t, id); build.Message != sourceDownloadExpired {
		t.Fatalf("message = %q, want %q", build.Message, sourceDownloadExpired)
	}
	f.wantFailureEvent(t, id, sourceDownloadExpired, events.BuildFailureSourceDownload)
}

func TestSweepExpiresAnUploadAfterTheResourceLock(t *testing.T) {
	t.Parallel()
	f := newSweepFixture(t)
	id := f.insertBuild(t, genDb.BuildStatusAwaitingUpload)
	start := time.Now()
	f.sweeper.now = func() time.Time {
		return start.Add(buildsource.UploadURLTTL + testSourceSweep.UploadGrace + testSweepSkew)
	}

	gate, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if rollbackErr := gate.Rollback(f.ctx); rollbackErr != nil && !errors.Is(rollbackErr, pgx.ErrTxClosed) {
			t.Errorf("release gate: %v", rollbackErr)
		}
	})
	if _, err = genDb.New(gate).LockResources(f.ctx, []uuid.UUID{f.resourceID}); err != nil {
		t.Fatal(err)
	}
	swept := make(chan error, 1)
	go func() {
		_, sweepErr := f.sweeper.Sweep(f.ctx)
		swept <- sweepErr
	}()
	dbtest.WaitForLockWaiters(t, f.pool, 1)
	wantStatus(t, f.build(t, id), genDb.BuildStatusAwaitingUpload)
	if err = gate.Rollback(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-swept; err != nil {
		t.Fatalf("sweep: %v", err)
	}
	wantStatus(t, f.build(t, id), genDb.BuildStatusFailed)
}

func TestSweepRetriesFailedSourceDeletes(t *testing.T) {
	t.Parallel()
	f := newSweepFixture(t)

	id := f.canceledWithFailingDeletes(t, testDeleteFailures)
	key := buildsource.Key(id)

	if result := f.sweep(t); result.SourcesDeleted != 0 {
		t.Fatalf("deleted %d sources while the bucket failed, want 0", result.SourcesDeleted)
	}
	if f.sourceDeleted(t, id) {
		t.Fatal("a failed delete marked the source deleted")
	}
	if !f.bucket.Has(key) {
		t.Fatal("the source is gone after a failed delete")
	}

	if result := f.sweep(t); result.SourcesDeleted != 1 {
		t.Fatalf("deleted %d sources on retry, want 1", result.SourcesDeleted)
	}
	if !f.sourceDeleted(t, id) {
		t.Fatal("the retried delete did not mark the source deleted")
	}
	if f.bucket.Has(key) {
		t.Fatal("the source is still in the bucket after the retry")
	}

	f.sweep(t)
	if n := f.bucket.DeleteCount(key); n != 1 {
		t.Fatalf("source deleted %d times, want 1", n)
	}
}

func TestSweepDeletesOrphanedSources(t *testing.T) {
	t.Parallel()
	f := newSweepFixture(t)
	now := time.Now()
	old := now.Add(-testOrphanAge)
	recent := now.Add(-testRecentAge)

	activeID := f.queued(t)
	activeKey := buildsource.Key(activeID)
	f.bucket.UploadAt(activeKey, old)

	cascadedID := f.insertBuild(t, genDb.BuildStatusAwaitingUpload)
	cascadedKey := buildsource.Key(cascadedID)
	f.bucket.UploadAt(cascadedKey, old)
	if _, err := f.pool.Exec(f.ctx, `DELETE FROM builds WHERE id = $1`, cascadedID); err != nil {
		t.Fatalf("delete build row: %v", err)
	}

	recentKey := buildsource.KeyPrefix + "recent.tar.gz"
	f.bucket.UploadAt(recentKey, recent)
	otherKey := "other/old.tar.gz"
	f.bucket.UploadAt(otherKey, old)

	orphanKeys := make([]string, 0, testOrphanCount)
	for i := range testOrphanCount {
		key := fmt.Sprintf("%sorphan-%05d.tar.gz", buildsource.KeyPrefix, i)
		f.bucket.UploadAt(key, old)
		orphanKeys = append(orphanKeys, key)
	}

	result := f.sweep(t)
	wantDeleted := testOrphanCount + 1
	if result.OrphansDeleted != wantDeleted {
		t.Fatalf("deleted %d orphans, want %d", result.OrphansDeleted, wantDeleted)
	}
	if f.bucket.Has(cascadedKey) {
		t.Fatal("the source of a deleted build row is still in the bucket")
	}
	for _, key := range orphanKeys {
		if f.bucket.Has(key) {
			t.Fatalf("orphan %s is still in the bucket", key)
		}
	}
	for _, key := range []string{activeKey, recentKey, otherKey} {
		if !f.bucket.Has(key) {
			t.Fatalf("%s was deleted", key)
		}
	}
}

func wantStatus(t *testing.T, b genDb.Build, want genDb.BuildStatus) {
	t.Helper()
	if b.Status != want {
		t.Fatalf("build %s status = %v, want %v", b.ID, b.Status, want)
	}
}
