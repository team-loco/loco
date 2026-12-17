package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/advisorylock"
	"github.com/team-loco/loco/api/pkg/imageresolver"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

func keyedRequest(f *deployFixture, key string) *deploymentv1.CreateDeploymentRequest {
	return keyedRequestIn(f.resourceID, f.envID, key)
}

func keyedRequestIn(resourceID, environmentID uuid.UUID, key string) *deploymentv1.CreateDeploymentRequest {
	return &deploymentv1.CreateDeploymentRequest{
		ResourceId:    resourceID.String(),
		Regions:       []string{testRegion},
		EnvironmentId: environmentID.String(),
		Spec: &deploymentv1.DeploymentSpec{
			Spec: &deploymentv1.DeploymentSpec_Service{Service: imageService()},
		},
		IdempotencyKey: key,
	}
}

func countDeployments(t *testing.T, f *deployFixture) int {
	t.Helper()
	var n int
	err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM deployment_requests WHERE resource_id = $1`, f.resourceID).
		Scan(&n)
	if err != nil {
		t.Fatalf("count deployments: %v", err)
	}
	return n
}

func TestCreateDeploymentWithAKeyTwiceReturnsTheFirstDeployment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	first, err := deployRequest(t, f, keyedRequest(f, "deploy-1"))
	if err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	second, err := deployRequest(t, f, keyedRequest(f, "deploy-1"))
	if err != nil {
		t.Fatalf("retried deploy: %v", err)
	}
	if second.GetDeploymentId() != first.GetDeploymentId() {
		t.Fatalf("retry returned %s, want %s", second.GetDeploymentId(), first.GetDeploymentId())
	}
	if second.GetBuild().GetImage() != first.GetBuild().GetImage() || second.GetBuild().GetImage() == "" {
		t.Fatalf("retry build image = %q, want %q", second.GetBuild().GetImage(), first.GetBuild().GetImage())
	}
	if n := countDeployments(t, f); n != 1 {
		t.Fatalf("deployments = %d, want 1", n)
	}
}

func TestCreateDeploymentWithOneKeyConcurrentlyCreatesOneDeployment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	const requests = 4
	ids := make([]string, requests)
	errs := make([]error, requests)
	var wg sync.WaitGroup
	for i := range requests {
		wg.Go(func() {
			created, err := deployRequest(t, f, keyedRequest(f, "deploy-1"))
			ids[i], errs[i] = created.GetDeploymentId(), err
		})
	}
	wg.Wait()
	for i := range requests {
		if errs[i] != nil {
			t.Fatalf("request %d: %v", i, errs[i])
		}
		if ids[i] != ids[0] {
			t.Fatalf("request %d returned %s, want %s", i, ids[i], ids[0])
		}
	}
	if n := countDeployments(t, f); n != 1 {
		t.Fatalf("deployments = %d, want 1", n)
	}
}

// failingResolver is a registry that is down.
type failingResolver struct{}

func (failingResolver) Resolve(context.Context, name.Reference) (imageresolver.Result, error) {
	return imageresolver.Result{}, errors.New("registry unavailable")
}

// waitForKeyLocks waits until this database holds count deployment key locks granted and waiting
// on one.
func waitForKeyLocks(t *testing.T, f *deployFixture, granted bool, count int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		err := f.pool.QueryRow(t.Context(), `
SELECT count(*) FROM pg_locks
WHERE locktype = 'advisory' AND classid = $1 AND granted = $2
  AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`,
			int64(advisorylock.DeploymentKey), granted).Scan(&n)
		if err != nil {
			t.Fatalf("read locks: %v", err)
		}
		if n == count {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("never saw %d deployment key locks with granted=%v", count, granted)
}

func TestCreateDeploymentRetryDuringTheOriginalNeverCreatesASecondDeployment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	// Holding the resource's row stops the original inside its transaction, after it took the key's lock.
	hold, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	release := sync.OnceFunc(func() {
		if rollbackErr := hold.Rollback(context.Background()); rollbackErr != nil {
			t.Errorf("release resource: %v", rollbackErr)
		}
	})
	var original, retry *deploymentv1.CreateDeploymentResponse
	var originalErr, retryErr error
	var wg sync.WaitGroup
	t.Cleanup(func() {
		release()
		wg.Wait()
	})
	if _, err = hold.Exec(t.Context(), `SELECT 1 FROM resources WHERE id = $1 FOR UPDATE`, f.resourceID); err != nil {
		t.Fatalf("hold resource: %v", err)
	}
	wg.Go(func() {
		original, originalErr = deployRequest(t, f, keyedRequest(f, "deploy-1"))
	})
	waitForKeyLocks(t, f, true, 1)

	// A retry whose registry call fails while the original runs gets an error, not a deployment.
	if _, err = deployResolving(t, f, failingResolver{}, keyedRequest(f, "deploy-1")); err == nil {
		t.Fatal("a retry that could not resolve its image succeeded while the original ran")
	}
	// A retry that resolves waits on the key until the original commits, then returns its deployment.
	wg.Go(func() {
		retry, retryErr = deployRequest(t, f, keyedRequest(f, "deploy-1"))
	})
	waitForKeyLocks(t, f, false, 1)
	release()
	wg.Wait()
	if originalErr != nil {
		t.Fatalf("original deploy: %v", originalErr)
	}
	if retryErr != nil {
		t.Fatalf("retried deploy: %v", retryErr)
	}
	if retry.GetDeploymentId() != original.GetDeploymentId() {
		t.Fatalf("retry returned %s, want %s", retry.GetDeploymentId(), original.GetDeploymentId())
	}
	if n := countDeployments(t, f); n != 1 {
		t.Fatalf("deployments = %d, want 1", n)
	}
	// Once the original committed, a retry whose registry is down still gets the deployment.
	late, err := deployResolving(t, f, failingResolver{}, keyedRequest(f, "deploy-1"))
	if err != nil || late.GetDeploymentId() != original.GetDeploymentId() {
		t.Fatalf("late retry = %v, %v; want %s", late, err, original.GetDeploymentId())
	}
}

func TestCreateDeploymentRefusesAKeyWithADifferentRequest(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	if _, err := deployRequest(t, f, keyedRequest(f, "deploy-1")); err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	changed := keyedRequest(f, "deploy-1")
	changed.GetSpec().GetService().Port = new(int32(9090))
	if _, err := deployRequest(t, f, changed); !errors.Is(err, errIdempotencyKeyReused) {
		t.Fatalf("err = %v, want %v", err, errIdempotencyKeyReused)
	}
	if n := countDeployments(t, f); n != 1 {
		t.Fatalf("deployments = %d, want 1", n)
	}
}

func TestCreateDeploymentWithDifferentKeysCreatesTwoDeployments(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	first, err := deployRequest(t, f, keyedRequest(f, "deploy-1"))
	if err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	second, err := deployRequest(t, f, keyedRequest(f, "deploy-2"))
	if err != nil {
		t.Fatalf("second deploy: %v", err)
	}
	if second.GetDeploymentId() == first.GetDeploymentId() {
		t.Fatalf("both keys returned %s", first.GetDeploymentId())
	}
	if n := countDeployments(t, f); n != 2 {
		t.Fatalf("deployments = %d, want 2", n)
	}
}

func TestCreateDeploymentWithoutAKeyCreatesEachTime(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	for range 2 {
		if _, err := deployRequest(t, f, keyedRequest(f, "")); err != nil {
			t.Fatalf("deploy: %v", err)
		}
	}
	if n := countDeployments(t, f); n != 2 {
		t.Fatalf("deployments = %d, want 2", n)
	}
}

func TestCreateDeploymentKeyBelongsToOneResourceAndEnvironment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	first, err := deployRequest(t, f, keyedRequest(f, "deploy-1"))
	if err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	stagingID := f.addStagingEnvironment(t)
	otherID := f.addService(t, "other")
	writeOther := genDb.EntityScope{EntityType: genDb.EntityTypeResource, EntityID: otherID, Scope: genDb.ScopeWrite}
	seedSpec := `UPDATE resource_environments SET spec = $3 WHERE resource_id = $1 AND environment_id = $2`
	for _, target := range []struct{ resourceID, environmentID uuid.UUID }{
		{f.resourceID, stagingID},
		{otherID, f.envID},
	} {
		if _, err = f.pool.Exec(
			t.Context(),
			seedSpec,
			target.resourceID,
			target.environmentID,
			sameRegionSpec,
		); err != nil {
			t.Fatalf("seed: %v", err)
		}
		request := keyedRequestIn(target.resourceID, target.environmentID, "deploy-1")
		other, deployErr := deployRequest(t, f, request, writeOther)
		if deployErr != nil {
			t.Fatalf("deploy %s in %s: %v", target.resourceID, target.environmentID, deployErr)
		}
		if other.GetDeploymentId() == first.GetDeploymentId() {
			t.Fatalf("deploy %s in %s returned the first deployment", target.resourceID, target.environmentID)
		}
	}
}

func TestCreateDeploymentRetryReturnsTheDeploymentAfterItsRegionIsRemoved(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	first, err := deployRequest(t, f, keyedRequest(f, "deploy-1"))
	if err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	seedDeployment(t, f, otherRegionSpec)
	if _, err = deployRequest(t, f, keyedRequest(f, "deploy-2")); err == nil {
		t.Fatal("a new deploy to the removed region succeeded")
	}
	second, err := deployRequest(t, f, keyedRequest(f, "deploy-1"))
	if err != nil {
		t.Fatalf("retried deploy: %v", err)
	}
	if second.GetDeploymentId() != first.GetDeploymentId() {
		t.Fatalf("retry returned %s, want %s", second.GetDeploymentId(), first.GetDeploymentId())
	}
}

func TestCreateDeploymentWithAKeyTwiceCreatesOneJobVersion(t *testing.T) {
	t.Parallel()
	f := newJobFixture(t, testJobSchedule)
	before := countDeployments(t, f.deployFixture)
	build := &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage}
	request := &deploymentv1.CreateDeploymentRequest{
		ResourceId:    f.resourceID.String(),
		EnvironmentId: f.envID.String(),
		Spec: &deploymentv1.DeploymentSpec{
			Spec: &deploymentv1.DeploymentSpec_Job{Job: &deploymentv1.JobDeploymentSpec{Build: build}},
		},
		IdempotencyKey: "job-1",
	}
	first, err := deployRequest(t, f.deployFixture, request, f.workspaceScopes...)
	if err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	second, err := deployRequest(t, f.deployFixture, request, f.workspaceScopes...)
	if err != nil {
		t.Fatalf("retried deploy: %v", err)
	}
	if second.GetDeploymentId() != first.GetDeploymentId() ||
		second.GetBuild().GetImage() != first.GetBuild().GetImage() {
		t.Fatalf("retry = %v, want %v", second, first)
	}
	if n := countDeployments(t, f.deployFixture); n != before+1 {
		t.Fatalf("deployments = %d, want %d", n, before+1)
	}
}

func TestHistoryPruningKeepsAKeyedDeploymentForADay(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	keyed, err := deployRequest(t, f, keyedRequest(f, "deploy-1"))
	if err != nil {
		t.Fatalf("keyed deploy: %v", err)
	}
	f.reportReady(t, f.placement(t, f.clusterID))
	if _, err = deployRequest(t, f, keyedRequest(f, "")); err != nil {
		t.Fatalf("next deploy: %v", err)
	}
	f.reportReady(t, f.placement(t, f.clusterID))
	id := uuid.MustParse(keyed.GetDeploymentId())
	f.pruneHistory(t, 1)
	if !f.deploymentExists(t, id) {
		t.Fatal("pruning deleted a keyed deployment created moments ago")
	}
	if _, err = f.pool.Exec(t.Context(),
		`UPDATE deployment_requests SET created_at = NOW() - INTERVAL '25 hours' WHERE id = $1`, id); err != nil {
		t.Fatalf("age deployment: %v", err)
	}
	f.pruneHistory(t, 1)
	if f.deploymentExists(t, id) {
		t.Fatal("pruning kept a keyed deployment older than a day")
	}
}
