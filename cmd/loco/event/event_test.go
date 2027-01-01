package event

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/stretchr/testify/require"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	"github.com/team-loco/loco/gen/go/loco/event/v1/eventv1connect"
	"github.com/team-loco/loco/internal/rpc/rpctest"
)

// resettingServer resets the connection of its first check and answers the second with an event.
type resettingServer struct {
	eventv1connect.UnimplementedEventServiceHandler

	cursors []string
}

func (s *resettingServer) ListEvents(
	_ context.Context, req *eventv1.ListEventsRequest,
) (*eventv1.ListEventsResponse, error) {
	s.cursors = append(s.cursors, req.GetFollowCursor())
	if len(s.cursors) == 1 {
		panic(http.ErrAbortHandler)
	}
	return &eventv1.ListEventsResponse{Events: []*eventv1.Event{{Id: "a"}}, FollowCursor: "after-a"}, nil
}

// stopWriter ends the follow once it prints.
type stopWriter struct {
	bytes.Buffer

	stop context.CancelFunc
}

func (w *stopWriter) Write(p []byte) (int, error) {
	w.stop()
	return w.Buffer.Write(p)
}

func TestFollowChecksAgainAfterAResetConnection(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service := &resettingServer{}
	server := connect.NewServer()
	eventv1connect.RegisterEventServiceHandler(server, service)
	client := eventv1connect.NewEventServiceClient(rpctest.HTTP2Client(t, server))
	out := &stopWriter{stop: cancel}

	err := followAfter(ctx, client, &eventv1.ListEventsRequest{}, nil, "start", &printer{out: out, json: true})

	require.NoError(t, err)
	require.Equal(t, []string{"start", "start"}, service.cursors)
	require.JSONEq(t, `{"id":"a"}`, out.String())
}
