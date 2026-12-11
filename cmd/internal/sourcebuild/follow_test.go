package sourcebuild

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"google.golang.org/protobuf/types/known/timestamppb"

	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	"github.com/team-loco/loco/gen/go/loco/build/v1/buildv1connect"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	"github.com/team-loco/loco/gen/go/loco/event/v1/eventv1connect"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/gen/go/loco/observability/v1/observabilityv1connect"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
	"github.com/team-loco/loco/gen/go/loco/workspace/v1/workspacev1connect"
	"github.com/team-loco/loco/internal/rpc"
)

// buildEventsService serves one org's workspace and streams one event about each build in streamed.
type buildEventsService struct {
	workspacev1connect.UnimplementedWorkspaceServiceHandler
	eventv1connect.UnimplementedEventServiceHandler
	streamed []string
}

func (*buildEventsService) GetWorkspace(_ context.Context, req *workspacev1.GetWorkspaceRequest) (
	*workspacev1.GetWorkspaceResponse, error,
) {
	return &workspacev1.GetWorkspaceResponse{
		Workspace: &workspacev1.Workspace{Id: req.GetWorkspaceId(), OrgId: "org-follow"},
	}, nil
}

func (s *buildEventsService) StreamEvents(
	ctx context.Context, _ *eventv1.StreamEventsRequest, stream eventv1connect.EventServiceStreamEventsServerStream,
) error {
	for _, subject := range s.streamed {
		event := &eventv1.Event{SubjectType: "build", SubjectId: subject}
		if err := stream.Send(&eventv1.StreamEventsResponse{Events: []*eventv1.Event{event}}); err != nil {
			return err
		}
	}
	<-ctx.Done()
	return nil
}

func followClients(t *testing.T, build buildv1connect.BuildServiceHandler,
	logs observabilityv1connect.ObservabilityServiceHandler, events *buildEventsService,
) *rpc.Clients {
	t.Helper()
	server := connect.NewServer()
	buildv1connect.RegisterBuildServiceHandler(server, build)
	observabilityv1connect.RegisterObservabilityServiceHandler(server, logs)
	workspacev1connect.RegisterWorkspaceServiceHandler(server, events)
	eventv1connect.RegisterEventServiceHandler(server, events)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	endpoint := httptest.NewServer(mux)
	t.Cleanup(endpoint.Close)
	return rpc.ForHost(endpoint.URL, "")
}

type countedBuilds struct {
	buildv1connect.UnimplementedBuildServiceHandler
	gets  atomic.Int32
	build *buildv1.Build
}

func (s *countedBuilds) GetBuild(context.Context, *buildv1.GetBuildRequest) (*buildv1.GetBuildResponse, error) {
	s.gets.Add(1)
	return &buildv1.GetBuildResponse{Build: s.build}, nil
}

func TestFollowReadsTheBuildOnlyForItsOwnEvents(t *testing.T) {
	buildID := "build-follow"
	initial := &buildv1.Build{Id: buildID, Status: buildv1.BuildStatus_BUILD_STATUS_QUEUED}
	follow := func(ctx context.Context, streamed ...string) (*buildv1.Build, int32, error) {
		builds := &countedBuilds{
			build: &buildv1.Build{Id: buildID, Status: buildv1.BuildStatus_BUILD_STATUS_SUCCEEDED},
		}
		events := &buildEventsService{streamed: streamed}
		clients := followClients(t, builds, observabilityv1connect.UnimplementedObservabilityServiceHandler{}, events)
		finished, err := NewFollower(clients, io.Discard).Follow(ctx, initial, "workspace-follow")
		return finished, builds.gets.Load(), err
	}

	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if _, gets, err := follow(ctx, "another-build"); gets != 0 || !errors.As(err, new(*detachedError)) {
		t.Fatalf("another build's event: %d reads, err %v; want none, then detached", gets, err)
	}
	finished, gets, err := follow(t.Context(), "another-build", buildID)
	if err != nil || gets != 1 || finished.GetStatus() != buildv1.BuildStatus_BUILD_STATUS_SUCCEEDED {
		t.Fatalf("own event: %v after %d reads (%v), want succeeded after one", finished.GetStatus(), gets, err)
	}
}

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
		name := StatusLabel(status)
		t.Run(name, func(t *testing.T) {
			buildID, clusterID := "build-drain", "cluster-drain"
			createdAt := timestamppb.Now()
			build := &buildv1.Build{Id: buildID, ClusterId: new(clusterID), Status: status,
				CreatedAt: createdAt}
			service := &blockedBackfill{started: make(chan struct{}), canceled: make(chan struct{}),
				build: build}
			clients := followClients(t, service, service, &buildEventsService{streamed: []string{buildID}})
			follower := NewFollower(clients, io.Discard)
			initial := &buildv1.Build{Id: buildID, ClusterId: new(clusterID),
				Status: buildv1.BuildStatus_BUILD_STATUS_RUNNING, CreatedAt: createdAt}
			// The backfill never ends, so only the drain budget can end Follow.
			start := time.Now()
			finished, err := follower.Follow(t.Context(), initial, "workspace-drain")
			if err != nil {
				t.Fatal(err)
			}
			if elapsed := time.Since(start); elapsed > 2*buildLogDrain {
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
