package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/team-loco/loco/api/limits"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestBuildingDeploymentImageReadPaths(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	buildID := f.queued(t)
	id := deployBuild(t, f, buildID)
	stored, err := f.queries.GetDeploymentByID(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	workspace := f.workspaceID(t).String()
	resources := NewResourceServer(
		f.pool,
		f.queries,
		testServiceDefaults(),
		testClusterSilentAfter,
		limits.Defaults(),
		nil,
		nil,
		nil,
		BucketConfig{},
	)
	check := func(want string) {
		t.Helper()
		got := f.getDeployment(t, id.String()).GetSpec().GetService().GetBuild().GetImage()
		if got != want {
			t.Errorf("GetDeployment image=%q, want %q", got, want)
		}
		listed := f.listDeployments(t, &deploymentv1.ListDeploymentsRequest{ResourceId: f.resourceID.String()})
		if len(listed.GetDeployments()) != 1 {
			t.Fatalf("listed deployments=%v", listed.GetDeployments())
		}
		listedImage := listed.GetDeployments()[0].GetBuild().GetImage()
		if listedImage != want {
			t.Errorf("ListDeployments image=%q, want %q", listedImage, want)
		}
		matches, listErr := resources.ListWorkspaceResources(f.ctx, &resourcev1.ListWorkspaceResourcesRequest{
			WorkspaceId: workspace, EnvironmentId: f.envID.String(), Query: want,
		})
		if listErr != nil {
			t.Fatal(listErr)
		}
		if len(matches.GetResources()) != 1 || matches.GetResources()[0].GetId() != f.resourceID.String() {
			t.Errorf("resource image query %q returned %v", want, matches.GetResources())
		}
		buckets, bucketErr := f.deploymentServer().
			QueryDeploymentBuckets(f.ctx, &deploymentv1.QueryDeploymentBucketsRequest{
				WorkspaceId:      workspace,
				EnvironmentId:    f.envID.String(),
				ResourceIds:      []string{f.resourceID.String()},
				StartTime:        timestamppb.New(stored.CreatedAt.Add(-time.Minute)),
				EndTime:          timestamppb.New(stored.CreatedAt.Add(time.Minute)),
				BucketCount:      1,
				MaxResourceNames: 1,
			})
		if bucketErr != nil {
			t.Fatal(bucketErr)
		}
		if len(buckets.GetBuckets()) != 1 {
			t.Fatalf("buckets=%v", buckets.GetBuckets())
		}
		bucketImage := buckets.GetBuckets()[0].GetOnlyDeployment().GetImage()
		if bucketImage != want {
			t.Errorf("bucket image=%q, want %q", bucketImage, want)
		}
		t.Logf(
			"image reads: GetDeployment=%q ListDeployments=%q resource matches=%d bucket=%q",
			got,
			listedImage,
			len(matches.GetResources()),
			bucketImage,
		)
	}
	repository := f.row(t, buildID).ImageRepository
	check(repository + ":" + loco.BuildImageTagPrefix + buildID)
	status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	status.ImageDigest = testImageDigest
	if err = f.agentServer().recordBuildStatus(f.ctx, f.clusterID, uuid.MustParse(buildID), status); err != nil {
		t.Fatal(err)
	}
	check(repository + "@" + testImageDigest)
}
