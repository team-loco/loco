package builds

import (
	"slices"
	"testing"
	"time"

	activityv1 "github.com/team-loco/loco/gen/go/loco/activity/v1"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/tests/e2e/platform"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestBuildOriginDoesNotBindItsImageToAnEnvironment(t *testing.T) {
	t.Parallel()
	const app, origin = "origin-build", "staging"
	w := p.NewTenant(t)
	created, err := p.User.Environment.CreateEnvironment(t.Context(), &environmentv1.CreateEnvironmentRequest{
		WorkspaceId: w.ID, Name: origin,
	})
	if err != nil {
		t.Fatal(err)
	}
	originID := created.GetEnvironmentId()
	dir := t.TempDir()
	p.CopyFixture(t, "build-app", dir)
	platform.WriteLocoFile(t, dir, locofile.File{
		Partial: app, Services: map[string]locofile.Service{app: platform.SourceService()},
	})
	w.MustLoco(t, dir, "deploy", "--env", origin, "--yes", "--wait")
	resourceID := w.ResourceID(t, app)
	builds, err := p.User.Build.ListBuilds(t.Context(), &buildv1.ListBuildsRequest{ResourceId: resourceID})
	if err != nil || len(builds.GetBuilds()) != 1 {
		t.Fatalf("initial builds = %v, error %v", builds, err)
	}
	build := builds.GetBuilds()[0]
	if build.GetOriginEnvironmentId() != originID || build.GetImageDigest() == "" {
		t.Fatalf("build origin %q, digest %q", build.GetOriginEnvironmentId(), build.GetImageDigest())
	}
	deployAndWait(t, w, resourceID, build.GetId(), "")
	image := build.GetImageRepository() + "@" + build.GetImageDigest()
	for _, environmentID := range []string{originID, w.EnvironmentID} {
		application, appErr := p.Placement(t.Context(), resourceID, environmentID)
		if appErr != nil || application.Spec.ServiceSpec.Deployment.Image != image {
			t.Fatalf(
				"environment %s application = %v, error %v, want image %s",
				environmentID, application, appErr, image,
			)
		}
		deployments, deploymentErr := p.User.Deployment.ListDeployments(
			t.Context(),
			&deploymentv1.ListDeploymentsRequest{
				ResourceId: resourceID, EnvironmentId: environmentID,
			},
		)
		if deploymentErr != nil || len(deployments.GetDeployments()) != 1 ||
			deployments.GetDeployments()[0].GetBuild().GetBuildId() != build.GetId() {
			t.Fatalf("environment %s deployments = %v, error %v", environmentID, deployments, deploymentErr)
		}
	}
	production, err := p.User.Build.ListBuilds(t.Context(), &buildv1.ListBuildsRequest{
		ResourceId: resourceID, OriginEnvironmentId: new(w.EnvironmentID),
	})
	if err != nil || len(production.GetBuilds()) != 0 {
		t.Fatalf("production build history = %v, error %v; staging origin must stay distinct", production, err)
	}
	staged, err := p.User.Build.ListBuilds(t.Context(), &buildv1.ListBuildsRequest{
		WorkspaceId: w.ID, OriginEnvironmentId: &originID, ResourceIds: []string{resourceID},
		Statuses: []buildv1.BuildStatus{buildv1.BuildStatus_BUILD_STATUS_SUCCEEDED},
	})
	if err != nil || len(staged.GetBuilds()) != 1 || staged.GetBuilds()[0].GetId() != build.GetId() ||
		staged.GetBuilds()[0].GetResourceName() != app {
		t.Fatalf("staging environment builds = %v, error %v", staged, err)
	}
	all, err := p.User.Build.ListBuilds(t.Context(), &buildv1.ListBuildsRequest{ResourceId: resourceID})
	if err != nil || len(all.GetBuilds()) != 1 || all.GetBuilds()[0].GetId() != build.GetId() {
		t.Fatalf("builds after reuse = %v, error %v; production must not rebuild", all, err)
	}
	checkActivity(t, w.ID, originID, []activityv1.ActivityKind{
		activityv1.ActivityKind_ACTIVITY_KIND_DEPLOYMENT, activityv1.ActivityKind_ACTIVITY_KIND_BUILD,
	})
	checkActivity(t, w.ID, w.EnvironmentID, []activityv1.ActivityKind{activityv1.ActivityKind_ACTIVITY_KIND_DEPLOYMENT})
	w.MustLoco(t, dir, "build", "get", build.GetId())
	w.MustLoco(t, dir, "build", "logs", build.GetId())
}

// checkActivity checks that an environment's activity over the last hour lists and counts exactly these kinds,
// each succeeded.
func checkActivity(t *testing.T, workspaceID, environmentID string, want []activityv1.ActivityKind) {
	t.Helper()
	start, end := timestamppb.New(time.Now().Add(-time.Hour)), timestamppb.New(time.Now().Add(time.Minute))
	listed, err := p.User.Activity.ListActivity(t.Context(), &activityv1.ListActivityRequest{
		WorkspaceId: workspaceID, EnvironmentId: environmentID, StartTime: start, EndTime: end,
		States: []activityv1.ActivityState{activityv1.ActivityState_ACTIVITY_STATE_SUCCEEDED},
	})
	if err != nil {
		t.Fatalf("environment %s activity: %v", environmentID, err)
	}
	var kinds []activityv1.ActivityKind
	for _, event := range listed.GetEvents() {
		switch {
		case event.GetDeployment() != nil:
			kinds = append(kinds, activityv1.ActivityKind_ACTIVITY_KIND_DEPLOYMENT)
		case event.GetBuild() != nil:
			kinds = append(kinds, activityv1.ActivityKind_ACTIVITY_KIND_BUILD)
		}
	}
	slices.Sort(kinds)
	if !slices.Equal(kinds, want) {
		t.Fatalf("environment %s activity kinds = %v, want %v", environmentID, kinds, want)
	}
	counted, err := p.User.Activity.QueryActivityBuckets(t.Context(), &activityv1.QueryActivityBucketsRequest{
		WorkspaceId: workspaceID, EnvironmentId: environmentID, StartTime: start, EndTime: end, BucketCount: 1,
	})
	if err != nil {
		t.Fatalf("environment %s activity buckets: %v", environmentID, err)
	}
	var total int32
	for _, bucket := range counted.GetBuckets() {
		for _, count := range bucket.GetCounts() {
			total += count.GetCount()
		}
	}
	if total != int32(len(want)) {
		t.Fatalf("environment %s activity buckets = %v, want %d events", environmentID, counted.GetBuckets(), len(want))
	}
}
