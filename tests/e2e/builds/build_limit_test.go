package builds

import (
	"strings"
	"testing"

	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// TestABuildPastTheOrganizationsLimitWaitsItsTurn builds two services of an organization that runs one build at once.
func TestABuildPastTheOrganizationsLimitWaitsItsTurn(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	locoadm(t, "org", "limits", "set", w.OrgID, "--concurrent-builds-per-org", "1", "--reason", "one build at once")
	service := func(name string) string {
		created, err := p.User.Resource.CreateResource(t.Context(), &resourcev1.CreateResourceRequest{
			WorkspaceId: w.ID, EnvironmentId: w.EnvironmentID, Name: name,
			Type: resourcev1.ResourceType_RESOURCE_TYPE_SERVICE,
			Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Service{Service: &resourcev1.ServiceSpec{
				Routing: &resourcev1.RoutingConfig{Port: new(int32(8080))},
				Regions: oneSmallReplica(),
			}}},
		})
		if err != nil {
			t.Fatalf("create resource %s: %v", name, err)
		}
		return created.GetResourceId()
	}
	firstService, secondService := service("e2e-limit-first"), service("e2e-limit-second")

	first := p.StartBuild(t, firstService, "limit-first")
	second := p.StartBuild(t, secondService, "limit-second")
	waiting := getBuild(t, second.ID)
	if waiting.ClusterId != nil || !strings.Contains(waiting.GetMessage(), "the organization runs 1 build at once") {
		t.Fatalf("second build is on cluster %q with message %q, want it waiting", waiting.GetClusterId(),
			waiting.GetMessage())
	}

	done := waitBuildFinished(t, first.ID)
	next := waitBuildFinished(t, second.ID)
	for _, build := range []*buildv1.Build{done, next} {
		if build.GetStatus() != buildv1.BuildStatus_BUILD_STATUS_SUCCEEDED {
			t.Fatalf("build %s ended %v: %s", build.GetId(), build.GetStatus(), build.GetMessage())
		}
	}
	if next.GetStartedAt().AsTime().Before(done.GetFinishedAt().AsTime()) {
		t.Errorf("second build started %s, before the first finished %s",
			next.GetStartedAt().AsTime(), done.GetFinishedAt().AsTime())
	}
}

// oneSmallReplica runs a service as one replica in the platform's region.
func oneSmallReplica() map[string]*resourcev1.RegionTarget {
	return map[string]*resourcev1.RegionTarget{
		p.Region: {Enabled: true, Cpu: "100m", Memory: "64Mi", MinReplicas: 1, MaxReplicas: 1},
	}
}
