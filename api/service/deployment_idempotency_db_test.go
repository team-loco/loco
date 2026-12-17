package service

import (
	"errors"
	"sync"
	"testing"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

func keyedRequest(f *deployFixture, key string) *deploymentv1.CreateDeploymentRequest {
	return &deploymentv1.CreateDeploymentRequest{
		ResourceId:    f.resourceID.String(),
		Regions:       []string{testRegion},
		EnvironmentId: f.envID.String(),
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
