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

// resettingServer resets its first stream before an event and its second after one.
type resettingServer struct {
	eventv1connect.UnimplementedEventServiceHandler

	cursors []string
	done    context.CancelFunc
}

func (s *resettingServer) StreamEvents(
	_ context.Context,
	req *eventv1.StreamEventsRequest,
	stream eventv1connect.EventServiceStreamEventsServerStream,
) error {
	s.cursors = append(s.cursors, req.GetCursor())
	switch len(s.cursors) {
	case 1:
		panic(http.ErrAbortHandler)
	case 2:
		if err := stream.Send(&eventv1.StreamEventsResponse{
			Events: []*eventv1.Event{{Id: "history"}, {Id: "a"}}, Cursor: "after-a",
		}); err != nil {
			return err
		}
		panic(http.ErrAbortHandler)
	default:
		s.done()
		return nil
	}
}

func TestFollowResumesAfterStreamReset(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service := &resettingServer{done: cancel}
	server := connect.NewServer()
	eventv1connect.RegisterEventServiceHandler(server, service)
	var out bytes.Buffer
	s := &stream{
		client: eventv1connect.NewEventServiceClient(rpctest.HTTP2Client(t, server)),
		req:    &eventv1.StreamEventsRequest{},
		seen:   map[string]bool{"history": true},
		out:    &printer{out: &out, json: true},
	}

	err := s.follow(ctx)

	require.ErrorIs(t, ctx.Err(), context.Canceled, "follow ended before the third stream: %v", err)
	require.Equal(t, []string{"", "", "after-a"}, service.cursors)
	require.JSONEq(t, `{"id":"a"}`, out.String())
}
