package service

import (
	"slices"
	"testing"

	"github.com/team-loco/loco/api/limits"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

func TestDeploymentRecordsImageDefaults(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	resolver := &fakeResolver{
		digest:     testDigest,
		entrypoint: []string{"/image/start", "hello world"},
		cmd:        []string{"--serve"},
	}
	server := NewDeploymentServer(
		f.pool,
		f.queries,
		resolver,
		testRegistryHost,
		testServiceDefaults(),
		testClusterSilentAfter,
		testMaxPlacementBytes,
		limits.Defaults(),
		nil,
	)
	seedDeployment(t, f, sameRegionSpec)
	ctx := f.tenant.owner(t)
	response, err := server.CreateDeployment(ctx, &deploymentv1.CreateDeploymentRequest{
		ResourceId:    f.resourceID.String(),
		EnvironmentId: f.envID.String(),
		Regions:       []string{testRegion},
		Spec: &deploymentv1.DeploymentSpec{
			Spec: &deploymentv1.DeploymentSpec_Service{Service: &deploymentv1.ServiceDeploymentSpec{
				Build: &deploymentv1.BuildSource{
					Type:       buildSourceTypeImage,
					Image:      testPublicImage,
					Entrypoint: []string{"spoofed"},
				},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := server.GetDeployment(ctx, &deploymentv1.GetDeploymentRequest{DeploymentId: response.GetDeploymentId()})
	if err != nil {
		t.Fatal(err)
	}
	spec := got.GetDeployment().GetSpec().GetService()
	source := spec.GetBuild()
	if !slices.Equal(source.GetEntrypoint(), resolver.entrypoint) || !slices.Equal(source.GetCmd(), resolver.cmd) {
		t.Fatalf("stored defaults = %v", source)
	}
	if len(spec.GetCommand()) != 0 || len(spec.GetArgs()) != 0 {
		t.Fatal("image defaults became runtime overrides")
	}
}
