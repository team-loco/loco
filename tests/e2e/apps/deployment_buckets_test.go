package apps

import (
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/tests/e2e/platform"
)

// TestDeploymentBucketsListTheNewestDeployments deploys an app twice and reads the window as one bucket.
func TestDeploymentBucketsListTheNewestDeployments(t *testing.T) {
	t.Parallel()
	const app = "e2e-bucket-deploys"
	w := p.NewTenant(t)
	dir := t.TempDir()
	service := platform.ImageService(p.PublicImage, w.Host(app))
	service.Env = map[string]string{versionModeKey: "first"}
	file := locofile.File{Partial: app, Services: map[string]locofile.Service{app: service}}
	platform.WriteLocoFile(t, dir, file)
	w.MustLoco(t, dir, "deploy", "--yes")
	service.Env = map[string]string{versionModeKey: "second"}
	file.Services[app] = service
	platform.WriteLocoFile(t, dir, file)
	w.MustLoco(t, dir, "deploy", "--yes")

	listed, err := p.User.Deployment.ListDeployments(
		t.Context(),
		&deploymentv1.ListDeploymentsRequest{ResourceId: w.ResourceID(t, app)},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.GetDeployments()) != 2 {
		t.Fatalf("deployments = %v, want two", listed.GetDeployments())
	}
	newest := listed.GetDeployments()[0]

	query := func(maxDeployments int32) *deploymentv1.DeploymentBucket {
		t.Helper()
		now := time.Now()
		response, queryErr := p.User.Deployment.QueryDeploymentBuckets(
			t.Context(),
			&deploymentv1.QueryDeploymentBucketsRequest{
				WorkspaceId:    w.ID,
				EnvironmentId:  w.EnvironmentID,
				StartTime:      timestamppb.New(now.Add(-time.Hour)),
				EndTime:        timestamppb.New(now.Add(time.Minute)),
				BucketCount:    1,
				MaxDeployments: maxDeployments,
			},
		)
		if queryErr != nil {
			t.Fatal(queryErr)
		}
		if len(response.GetBuckets()) != 1 {
			t.Fatalf("buckets = %v, want one", response.GetBuckets())
		}
		return response.GetBuckets()[0]
	}

	bucket := query(1)
	if bucket.GetDeploymentCount() != 2 || len(bucket.GetDeployments()) != 1 {
		t.Fatalf("bucket = %v, want two deployments and one listed", bucket)
	}
	got := bucket.GetDeployments()[0]
	complete := got.GetResourceName() == app && got.GetImage() != "" && got.GetCreatedAt() != nil
	if got.GetId() != newest.GetId() || !complete {
		t.Fatalf("listed deployment = %v, want the newest, %s, with its image and time", got, app)
	}
	if both := query(2).GetDeployments(); len(both) != 2 || both[0].GetId() != newest.GetId() {
		t.Fatalf("listed deployments = %v, want both, newest first", both)
	}
	if none := query(0).GetDeployments(); len(none) != 0 {
		t.Fatalf("listed deployments without a cap = %v, want none", none)
	}
}
