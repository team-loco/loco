package builds

import (
	"path"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"

	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/tests/e2e/platform"
)

// TestAVolumeAboveAFolderABuiltImageDeclaresIsRefused builds an image that declares a folder with VOLUME. The
// service runs with a volume at the folder and is refused one above it.
func TestAVolumeAboveAFolderABuiltImageDeclaresIsRefused(t *testing.T) {
	t.Parallel()
	const volumeName = "built-files"
	w := p.NewTenant(t)
	create := func(name string, resourceType resourcev1.ResourceType, spec *resourcev1.ResourceSpec) string {
		created, err := p.User.Resource.CreateResource(t.Context(), &resourcev1.CreateResourceRequest{
			WorkspaceId: w.ID, EnvironmentId: w.EnvironmentID, Name: name, Type: resourceType, Spec: spec,
		})
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		return created.GetResourceId()
	}
	volumeID := create(volumeName, resourcev1.ResourceType_RESOURCE_TYPE_VOLUME, &resourcev1.ResourceSpec{
		Spec: &resourcev1.ResourceSpec_Volume{Volume: &deploymentv1.VolumeSpec{Region: p.Region, SizeGib: 1}},
	})
	serviceID := create("built-volume-app", resourcev1.ResourceType_RESOURCE_TYPE_SERVICE, &resourcev1.ResourceSpec{
		Spec: &resourcev1.ResourceSpec_Service{Service: &resourcev1.ServiceSpec{
			Routing: &resourcev1.RoutingConfig{Port: new(int32(8080))}, Regions: oneSmallReplica(),
		}},
	})
	build := waitBuildFinished(t, p.StartVolumeBuild(t, serviceID, "volume").ID)
	if build.GetStatus() != buildv1.BuildStatus_BUILD_STATUS_SUCCEEDED {
		t.Fatalf("build ended %v: %s", build.GetStatus(), build.GetMessage())
	}
	deploy := func(mountPath string) (*deploymentv1.CreateDeploymentResponse, error) {
		return p.User.Deployment.CreateDeployment(t.Context(), &deploymentv1.CreateDeploymentRequest{
			ResourceId: serviceID, EnvironmentId: w.EnvironmentID, Regions: []string{p.Region},
			Spec: &deploymentv1.DeploymentSpec{
				Spec: &deploymentv1.DeploymentSpec_Service{Service: &deploymentv1.ServiceDeploymentSpec{
					Build:  &deploymentv1.BuildSource{Type: dockerfileBuild, BuildId: new(build.GetId())},
					Port:   new(int32(8080)),
					Volume: &deploymentv1.VolumeMount{VolumeId: volumeID, Path: mountPath},
				}},
			},
		})
	}

	_, err := deploy(path.Dir(platform.BuiltVolumeFolder))
	if connect.CodeOf(err) != connect.CodeInvalidArgument ||
		!strings.Contains(err.Error(), platform.BuiltVolumeFolder) {
		t.Fatalf("mount above the folder = %v, want INVALID_ARGUMENT that names %s", err, platform.BuiltVolumeFolder)
	}
	deployed, err := deploy(platform.BuiltVolumeFolder)
	if err != nil {
		t.Fatalf("mount at the folder: %v", err)
	}
	waitDeploymentRunning(t, deployed.GetDeploymentId(), "the service with the volume at the folder")

	if _, err = p.User.Resource.DeleteResource(
		t.Context(), &resourcev1.DeleteResourceRequest{ResourceId: serviceID},
	); err != nil {
		t.Fatalf("delete the service: %v", err)
	}
	w.DeleteVolume(t, volumeID, volumeName)
}
