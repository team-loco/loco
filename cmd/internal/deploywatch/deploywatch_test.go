package deploywatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectinprocess"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/gen/go/loco/deployment/v1/deploymentv1connect"
)

type watchStream = deploymentv1connect.DeploymentServiceWatchDeploymentServerStream

// watchServer answers the nth WatchDeployment call, counted from 0, with watch.
type watchServer struct {
	deploymentv1connect.UnimplementedDeploymentServiceHandler

	watch    func(ctx context.Context, call int, stream watchStream) error
	afterSeq []int64
}

func (s *watchServer) WatchDeployment(
	ctx context.Context,
	req *deploymentv1.WatchDeploymentRequest,
	stream watchStream,
) error {
	s.afterSeq = append(s.afterSeq, req.GetAfterSeq())
	return s.watch(ctx, len(s.afterSeq)-1, stream)
}

func (s *watchServer) server() *connect.Server {
	server := connect.NewServer()
	deploymentv1connect.RegisterDeploymentServiceHandler(server, s)
	return server
}

// overHTTP2 serves s on a local HTTP/2 server and returns a client of it.
func overHTTP2(t *testing.T, s *watchServer) deploymentv1connect.DeploymentServiceClient {
	t.Helper()
	mux := http.NewServeMux()
	connecthttp.Mount(mux, s.server())
	srv := httptest.NewUnstartedServer(mux)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return deploymentv1connect.NewDeploymentServiceClient(
		connect.NewClient(connecthttp.NewTransport(srv.Client(), srv.URL)),
	)
}

func ignoreEvent(*deploymentv1.WatchDeploymentResponse) error { return nil }

func deploying(seq int64) *deploymentv1.WatchDeploymentResponse {
	return &deploymentv1.WatchDeploymentResponse{
		Deployment: &deploymentv1.Deployment{Status: deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_DEPLOYING},
		Activity:   []*deploymentv1.Activity{{Seq: seq}},
	}
}

func TestFollowResumesAfterStreamReset(t *testing.T) {
	service := &watchServer{
		watch: func(_ context.Context, call int, stream watchStream) error {
			if call == 0 {
				if err := stream.Send(deploying(7)); err != nil {
					return err
				}
				// net/http resets the HTTP/2 stream with INTERNAL_ERROR.
				panic(http.ErrAbortHandler)
			}
			return stream.Send(&deploymentv1.WatchDeploymentResponse{Deployment: &deploymentv1.Deployment{
				Status:    deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_RUNNING,
				StartedAt: timestamppb.Now(),
			}})
		},
	}

	final, err := Follow(t.Context(), overHTTP2(t, service), "dep", ignoreEvent)

	require.NoError(t, err)
	require.Equal(t, deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_RUNNING, final.GetStatus())
	require.Equal(t, []int64{0, 7}, service.afterSeq)
}

func TestFollowStopsOnAPIInternalError(t *testing.T) {
	service := &watchServer{
		watch: func(context.Context, int, watchStream) error {
			return connect.NewError(
				connect.CodeInternal, "stream error: stream ID 1; INTERNAL_ERROR; received from peer",
			)
		},
	}

	_, err := Follow(t.Context(), overHTTP2(t, service), "dep", ignoreEvent)

	require.Equal(t, connect.CodeInternal, connect.CodeOf(err))
	require.Len(t, service.afterSeq, 1)
}

func TestFollowGivesUpWhenNoStreamDelivers(t *testing.T) {
	for _, test := range []struct {
		name  string
		retry func(ctx context.Context) error
		cause string
	}{
		{
			name:  "new streams fail",
			retry: func(context.Context) error { return connect.NewError(connect.CodeUnavailable, "down") },
			cause: "unavailable: down",
		},
		{
			name: "a new stream hangs",
			retry: func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			},
			cause: "unavailable: dropped",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// The first stream outlives reconnectTimeout before it drops.
				const quiet = 2 * reconnectTimeout
				service := &watchServer{
					watch: func(ctx context.Context, call int, stream watchStream) error {
						if call > 0 {
							return test.retry(ctx)
						}
						if err := stream.Send(deploying(1)); err != nil {
							return err
						}
						time.Sleep(quiet)
						return connect.NewError(connect.CodeUnavailable, "dropped")
					},
				}
				ctx, cancel := context.WithTimeout(t.Context(), 10*reconnectTimeout)
				defer cancel()
				client := deploymentv1connect.NewDeploymentServiceClient(
					connect.NewClient(connectinprocess.New(service.server())),
				)
				start := time.Now()

				_, err := Follow(ctx, client, "dep", ignoreEvent)

				require.EqualError(t, err, "watch deployment dep: could not reconnect for 5m0s: "+test.cause)
				require.Equal(t, quiet+reconnectTimeout, time.Since(start))
			})
		})
	}
}
