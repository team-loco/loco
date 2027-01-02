package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"github.com/team-loco/loco/agent/pkg/buildwatch"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	"github.com/team-loco/loco/gen/go/loco/agent/v1/agentv1connect"
)

const (
	testStreamHeartbeat = 100 * time.Millisecond
	testStreamWait      = 10 * time.Second
)

func heartbeatAck() *agentv1.SyncResponse {
	return &agentv1.SyncResponse{Message: &agentv1.SyncResponse_HeartbeatAck{HeartbeatAck: &agentv1.HeartbeatAck{}}}
}

// waitForSyncEnd fails the test unless the stream ends in time, and returns what it ended with.
func waitForSyncEnd(t *testing.T, done <-chan struct{}, syncErr *error) error {
	t.Helper()
	select {
	case <-done:
		return *syncErr
	case <-time.After(testStreamWait):
		t.Fatalf("the sync stream is still open after %s", testStreamWait)
		return nil
	}
}

// stuckServer answers the first answers messages, then neither reads nor sends while its connection stays up.
type stuckServer struct {
	agentv1connect.UnimplementedAgentServiceHandler
	answers int
}

func (s *stuckServer) Sync(ctx context.Context, stream agentv1connect.AgentServiceSyncServerStream) error {
	for range s.answers {
		if _, err := stream.Receive(); err != nil {
			return err
		}
		if err := stream.Send(heartbeatAck()); err != nil {
			return err
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

func TestSyncEndsWhenTheAPIStopsAnswering(t *testing.T) {
	for name, tc := range map[string]struct {
		answers int
		want    error
	}{
		"before its first answer": {answers: 0, want: errAPIUnheard},
		"after it answered":       {answers: 2, want: errAPISilent},
	} {
		t.Run(name, func(t *testing.T) {
			a := syncAgent(t, startSyncServer(t, &stuckServer{answers: tc.answers}), 1)
			a.heartbeatInterval = testStreamHeartbeat
			done, syncErr := runSyncLoop(t, a)
			if err := waitForSyncEnd(t, done, syncErr); !errors.Is(err, tc.want) {
				t.Fatalf("sync ended with %v, want %v", err, tc.want)
			}
		})
	}
}

// slowServer asks for the status of every placement in an inventory, spends handling on every status before it
// reads the next message, and answers each.
type slowServer struct {
	agentv1connect.UnimplementedAgentServiceHandler
	handling time.Duration
	statuses int
	handled  chan time.Duration
}

func (s *slowServer) Sync(ctx context.Context, stream agentv1connect.AgentServiceSyncServerStream) error {
	var started time.Time
	for statuses := 0; statuses < s.statuses; {
		msg, err := stream.Receive()
		if err != nil {
			return err
		}
		ask := &agentv1.SendStatuses{}
		for _, entry := range msg.GetInventoryChunk().GetEntries() {
			ask.PlacementIds = append(ask.PlacementIds, entry.GetPlacementId())
		}
		if len(ask.GetPlacementIds()) > 0 {
			if err := stream.Send(&agentv1.SyncResponse{
				Message: &agentv1.SyncResponse_SendStatuses{SendStatuses: ask},
			}); err != nil {
				return err
			}
		}
		if msg.GetStatus() == nil {
			continue
		}
		if statuses == 0 {
			started = time.Now()
		}
		statuses++
		time.Sleep(s.handling)
		if err := stream.Send(heartbeatAck()); err != nil {
			return err
		}
	}
	s.handled <- time.Since(started)
	<-ctx.Done()
	return ctx.Err()
}

func TestSyncOutlastsAStatusBacklogLongerThanTheSilenceLimit(t *testing.T) {
	const placements = 400
	server := &slowServer{handling: 4 * time.Millisecond, statuses: placements, handled: make(chan time.Duration, 1)}
	a := syncAgent(t, startSyncServer(t, server), placements)
	a.heartbeatInterval = testStreamHeartbeat
	done, syncErr := runSyncLoop(t, a)
	select {
	case took := <-server.handled:
		if limit := silentHeartbeats * a.heartbeatInterval; took <= limit {
			t.Fatalf("the backlog took %s, want longer than the silence limit of %s", took, limit)
		}
	case <-done:
		t.Fatalf("sync ended while the API worked through the statuses: %v", *syncErr)
	case <-time.After(testStreamWait):
		t.Fatal("the API did not receive every status")
	}
}

// heldBuilds holds every build until release closes, then counts it in handled.
type heldBuilds struct {
	buildwatch.Disabled
	release chan struct{}
	handled chan struct{}
}

func (b heldBuilds) Handle(ctx context.Context, _ *agentv1.SyncResponse, _ buildwatch.Sink) {
	select {
	case <-b.release:
		b.handled <- struct{}{}
	case <-ctx.Done():
	}
}

func sendBuilds(stream agentv1connect.AgentServiceSyncServerStream, count int) error {
	for range count {
		start := &agentv1.SyncResponse{Message: &agentv1.SyncResponse_StartBuild{StartBuild: &agentv1.StartBuild{}}}
		if err := stream.Send(start); err != nil {
			return err
		}
	}
	return nil
}

// buildingServer sends builds, then answers all the time.
type buildingServer struct {
	agentv1connect.UnimplementedAgentServiceHandler
	builds int
}

func (s *buildingServer) Sync(ctx context.Context, stream agentv1connect.AgentServiceSyncServerStream) error {
	if err := sendBuilds(stream, s.builds); err != nil {
		return err
	}
	answer := time.NewTicker(testStreamHeartbeat / 10)
	defer answer.Stop()
	for {
		select {
		case <-answer.C:
			if err := stream.Send(heartbeatAck()); err != nil {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func TestSyncOutlastsABuildQueueFullForLongerThanTheSilenceLimit(t *testing.T) {
	server := &buildingServer{}
	a := syncAgent(t, startSyncServer(t, server), 1)
	// One build is in hand, the queue is full and the rest wait on the stream.
	server.builds = 2 * (a.cfg.BuildQueueSize + 1)
	builds := heldBuilds{release: make(chan struct{}), handled: make(chan struct{}, server.builds)}
	a.builds = builds
	a.heartbeatInterval = testStreamHeartbeat
	done, syncErr := runSyncLoop(t, a)
	select {
	case <-done:
		t.Fatalf("sync ended while the agent's build queue was full: %v", *syncErr)
	case <-time.After(3 * silentHeartbeats * testStreamHeartbeat):
	}
	close(builds.release)
	deadline := time.After(testStreamWait)
	for handled := range server.builds {
		select {
		case <-builds.handled:
		case <-done:
			t.Fatalf("sync ended after %d of %d builds: %v", handled, server.builds, *syncErr)
		case <-deadline:
			t.Fatalf("the agent handled %d of %d builds", handled, server.builds)
		}
	}
}

// removingServer sends builds, then ends the stream as the API does for a removed cluster.
type removingServer struct {
	agentv1connect.UnimplementedAgentServiceHandler
	builds int
}

func (s *removingServer) Sync(_ context.Context, stream agentv1connect.AgentServiceSyncServerStream) error {
	if err := sendBuilds(stream, s.builds); err != nil {
		return err
	}
	return connect.NewError(connect.CodePermissionDenied, testClusterRemoved)
}

func TestSyncReturnsTheAPIsStatusWhileItsBuildQueueIsFull(t *testing.T) {
	server := &removingServer{}
	a := syncAgent(t, startSyncServer(t, server), 1)
	a.builds = heldBuilds{}
	a.heartbeatInterval = testStreamHeartbeat
	// One build is in hand, the queue is full and the rest wait on the stream.
	server.builds = 2 * a.cfg.BuildQueueSize
	ended := make(chan error, 1)
	go func() { ended <- a.runSync(t.Context()) }()
	select {
	case err := <-ended:
		if connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Fatalf("sync ended with %v, want the API's PermissionDenied", err)
		}
	case <-time.After(testStreamWait):
		t.Fatalf("the agent still runs %s after the API ended the stream", testStreamWait)
	}
}

func TestUnaryCallsEndWhenTheAPINeverAnswers(t *testing.T) {
	var listen net.ListenConfig
	listener, err := listen.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// The kernel accepts connections and nothing reads them.
	t.Cleanup(func() {
		if closeErr := listener.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	url := "http://" + listener.Addr().String()
	transport := controlPlaneTransport(url, "", time.Hour, time.Hour)
	t.Cleanup(transport.CloseIdleConnections)
	client := agentv1connect.NewAgentServiceClient(connect.NewClient(
		connecthttp.NewTransport(&http.Client{Transport: transport}, url), unaryDeadline(testStreamHeartbeat),
	))
	ended := make(chan error, 1)
	go func() {
		_, registerErr := client.Register(t.Context(), &agentv1.RegisterRequest{})
		ended <- registerErr
	}()
	select {
	case err := <-ended:
		if connect.CodeOf(err) != connect.CodeDeadlineExceeded {
			t.Fatalf("register ended with %v, want DeadlineExceeded", err)
		}
	case <-time.After(testStreamWait):
		t.Fatalf("register still waits after %s", testStreamWait)
	}
}
