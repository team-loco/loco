package sourcebuild

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"google.golang.org/protobuf/types/known/timestamppb"

	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	"github.com/team-loco/loco/gen/go/loco/build/v1/buildv1connect"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/gen/go/loco/observability/v1/observabilityv1connect"
	"github.com/team-loco/loco/internal/rpc"
)

type blockedBackfill struct {
	buildv1connect.UnimplementedBuildServiceHandler
	observabilityv1connect.UnimplementedObservabilityServiceHandler
	started  chan struct{}
	canceled chan struct{}
	build    *buildv1.Build
}

func (s *blockedBackfill) GetBuild(ctx context.Context, _ *buildv1.GetBuildRequest) (*buildv1.GetBuildResponse, error) {
	select {
	case <-s.started:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return &buildv1.GetBuildResponse{Build: s.build}, nil
}

func (s *blockedBackfill) QueryLogs(ctx context.Context, _ *observabilityv1.QueryLogsRequest) (
	*observabilityv1.QueryLogsResponse, error,
) {
	close(s.started)
	<-ctx.Done()
	close(s.canceled)
	return nil, ctx.Err()
}

func TestFollowBoundsBlockedBackfillAfterBuildFinishes(t *testing.T) {
	for _, status := range []buildv1.BuildStatus{
		buildv1.BuildStatus_BUILD_STATUS_SUCCEEDED,
		buildv1.BuildStatus_BUILD_STATUS_FAILED,
		buildv1.BuildStatus_BUILD_STATUS_CANCELED,
	} {
		t.Run(status.String(), func(t *testing.T) {
			buildID, clusterID := "build-drain", "cluster-drain"
			createdAt := timestamppb.Now()
			build := &buildv1.Build{Id: buildID, ClusterId: new(clusterID), Status: status,
				CreatedAt: createdAt}
			service := &blockedBackfill{started: make(chan struct{}), canceled: make(chan struct{}),
				build: build}
			server := connect.NewServer()
			buildv1connect.RegisterBuildServiceHandler(server, service)
			observabilityv1connect.RegisterObservabilityServiceHandler(server, service)
			mux := http.NewServeMux()
			connecthttp.Mount(mux, server)
			endpoint := httptest.NewServer(mux)
			defer endpoint.Close()
			clients := rpc.ForHost(endpoint.URL, "")
			follower := NewFollower(clients, io.Discard)
			initial := &buildv1.Build{Id: buildID, ClusterId: new(clusterID),
				Status: buildv1.BuildStatus_BUILD_STATUS_RUNNING, CreatedAt: createdAt}
			// The backfill never ends, so only the drain budget can end Follow.
			start := time.Now()
			finished, err := follower.Follow(t.Context(), initial, "workspace-drain")
			if err != nil {
				t.Fatal(err)
			}
			if elapsed := time.Since(start); elapsed > buildPollInterval+2*buildLogDrain {
				t.Fatalf("Follow returned %s after it started, past the %s drain budget", elapsed, buildLogDrain)
			}
			actual := finished.GetStatus()
			if actual != status {
				t.Fatalf("status = %v, want %v", actual, status)
			}
			<-service.canceled
		})
	}
}

func TestABuildWithoutItsSourceSaysWhereItComesFrom(t *testing.T) {
	for _, tc := range []struct{ sourceType, label, description string }{
		{"github", "fetching source", "Build b1 is fetching source"},
		{"upload", "awaiting upload", "Build b1 is waiting for its source"},
	} {
		status := buildv1.BuildStatus_BUILD_STATUS_AWAITING_UPLOAD
		build := &buildv1.Build{Id: "b1", Status: status, SourceType: tc.sourceType}
		if got := StatusLabel(build); got != tc.label {
			t.Errorf("StatusLabel of a build with source type %q = %q, want %q", tc.sourceType, got, tc.label)
		}
		if got := Describe(build); got != tc.description {
			t.Errorf("Describe of a build with source type %q = %q, want %q", tc.sourceType, got, tc.description)
		}
	}
}

func TestAWaitingBuildSaysWhyItWaits(t *testing.T) {
	const reason = "Waiting for another build to finish: the organization runs 5 builds at once"
	queued := buildv1.BuildStatus_BUILD_STATUS_QUEUED
	waiting := &buildv1.Build{Id: "b1", Status: queued, Message: reason}
	if got, want := Describe(waiting), "Build b1 queued: "+reason; got != want {
		t.Errorf("waiting build = %q, want %q", got, want)
	}
	started := &buildv1.Build{Id: "b1", Status: queued, Message: "queued", ClusterId: new("c1")}
	if got, want := Describe(started), "Build b1 queued"; got != want {
		t.Errorf("started build = %q, want %q", got, want)
	}
}
