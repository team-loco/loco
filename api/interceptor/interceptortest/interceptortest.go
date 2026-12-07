// Package interceptortest provides RPC handlers for testing the API's interceptors.
package interceptortest

import (
	"context"

	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	"github.com/team-loco/loco/gen/go/loco/event/v1/eventv1connect"
)

// HeldEvents sends one batch on each event stream and holds it open until the client leaves.
type HeldEvents struct {
	eventv1connect.UnimplementedEventServiceHandler
}

func (HeldEvents) ListEvents(context.Context, *eventv1.ListEventsRequest) (*eventv1.ListEventsResponse, error) {
	return &eventv1.ListEventsResponse{}, nil
}

func (HeldEvents) StreamEvents(
	ctx context.Context,
	_ *eventv1.StreamEventsRequest,
	stream eventv1connect.EventServiceStreamEventsServerStream,
) error {
	if err := stream.Send(&eventv1.StreamEventsResponse{}); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}
