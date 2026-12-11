package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/rogpeppe/go-internal/testscript"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	"github.com/team-loco/loco/gen/go/loco/event/v1/eventv1connect"
	"github.com/team-loco/loco/internal/rpcerr"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var errFakeStreamDropped = errors.New("fakeapi: event stream dropped")

// fakeHistoryEvents is how many events exist before a script publishes more.
const fakeHistoryEvents = 5

var fakeEventEpoch = time.Date(2026, time.October, 9, 12, 0, 0, 0, time.UTC)

type fakeEvents struct {
	published int
	// drop ends the open stream with Unavailable after it sends what it has.
	drop bool
	// wake closes when an event is published or the stream is dropped.
	wake chan struct{}
	// cursors holds the cursor of each StreamEvents request.
	cursors []string
}

func cmdFakeEvents(ts *testscript.TestScript, api *fakeAPI, neg bool, args []string) bool {
	api.mu.Lock()
	defer api.mu.Unlock()
	events := &api.platform.events
	switch args[0] {
	case "publish-event":
		requireArgs(ts, neg, args, 1, "fakeapi publish-event")
		events.published++
		events.notify()
	case "drop-event-stream":
		requireArgs(ts, neg, args, 1, "fakeapi drop-event-stream")
		events.drop = true
		events.notify()
	case "event-stream-cursors":
		requireArgs(ts, neg, args, 2, "fakeapi event-stream-cursors <cursors>")
		if got := fmt.Sprint(events.cursors); got != args[1] {
			ts.Fatalf("event-stream-cursors = %s, want %s", got, args[1])
		}
	default:
		return false
	}
	return true
}

func (e *fakeEvents) notify() {
	close(e.wake)
	e.wake = make(chan struct{})
}

// event returns the event with sequence number seq; the workspace's resources take turns.
func (p *fakePlatform) event(seq int64) *eventv1.Event {
	resourceID := ""
	if len(p.resources) > 0 {
		resourceID = p.resources[int(seq-1)%len(p.resources)].GetId()
	}
	return &eventv1.Event{
		Id: fmt.Sprintf("event-id-%d", seq), Seq: seq, Type: fmt.Sprintf("event-%d", seq),
		Message: p.message, Producer: &eventv1.Producer{Type: "agent"}, RequestId: fmt.Sprintf("request-%d", seq),
		ResourceId: resourceID, EnvironmentId: fakeEnvironmentID,
		OccurredAt: timestamppb.New(fakeEventEpoch.Add(time.Duration(seq) * time.Minute)),
	}
}

func (p *fakePlatform) eventCount() int64 {
	return int64(fakeHistoryEvents + p.events.published)
}

func eventMatches(event *eventv1.Event, filter *eventv1.EventFilter, environmentID string, resourceIDs []string) bool {
	inScope := environmentID == event.GetEnvironmentId() &&
		(len(resourceIDs) == 0 || slices.Contains(resourceIDs, event.GetResourceId()))
	typed := len(filter.GetTypes()) == 0 || slices.Contains(filter.GetTypes(), event.GetType())
	requested := filter.GetRequestId() == "" || filter.GetRequestId() == event.GetRequestId()
	return inScope && typed && requested
}

type fakeEventService struct {
	eventv1connect.UnimplementedEventServiceHandler
	api *fakeAPI
}

func (s *fakeEventService) ListEvents(
	_ context.Context,
	req *eventv1.ListEventsRequest,
) (*eventv1.ListEventsResponse, error) {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	p := s.api.platform
	p.eventPageSizes = append(p.eventPageSizes, req.GetPageSize())
	before := p.eventCount() + 1
	if req.GetPageToken() != "" {
		var err error
		if before, err = strconv.ParseInt(req.GetPageToken(), 10, 64); err != nil {
			return nil, err
		}
	}
	size := 2
	if req.GetPageSize() > 0 {
		size = min(size, int(req.GetPageSize()))
	}
	var events []*eventv1.Event
	seq := before - 1
	for ; seq > 0 && len(events) < size; seq-- {
		event := p.event(seq)
		if eventMatches(event, req.GetFilter(), req.GetEnvironmentId(), req.GetResourceIds()) {
			events = append(events, event)
		}
	}
	next := ""
	if seq > 0 {
		next = strconv.FormatInt(seq+1, 10)
	}
	// The cursor sits one event behind the newest, as when an event is published while history is read.
	cursor := strconv.FormatInt(p.eventCount()-1, 10)
	return &eventv1.ListEventsResponse{Events: events, NextPageToken: next, StreamCursor: cursor}, nil
}

func (s *fakeEventService) StreamEvents(
	ctx context.Context,
	req *eventv1.StreamEventsRequest,
	stream eventv1connect.EventServiceStreamEventsServerStream,
) error {
	info, _ := connect.CallInfoForServerContext(ctx)
	spec := connect.Spec{Procedure: eventv1connect.EventServiceStreamEventsProcedure}
	if _, _, err := s.api.authenticate(spec, info.RequestHeader()); err != nil {
		return err
	}
	if req.GetResourceId() != "" {
		return s.streamBuildEvents(ctx, req.GetResourceId(), stream)
	}
	position, err := strconv.ParseInt(req.GetCursor(), 10, 64)
	if err != nil {
		return rpcerr.New(connect.CodeInvalidArgument, err)
	}
	s.api.mu.Lock()
	s.api.platform.events.cursors = append(s.api.platform.events.cursors, req.GetCursor())
	s.api.mu.Unlock()
	for {
		s.api.mu.Lock()
		p := s.api.platform
		var events []*eventv1.Event
		for ; position < p.eventCount(); position++ {
			event := p.event(position + 1)
			if eventMatches(event, req.GetFilter(), req.GetEnvironmentId(), req.GetResourceIds()) {
				events = append(events, event)
			}
		}
		drop, wake := p.events.drop, p.events.wake
		p.events.drop = false
		s.api.mu.Unlock()
		if len(events) > 0 {
			if err := stream.Send(&eventv1.StreamEventsResponse{
				Events: events, Cursor: strconv.FormatInt(position, 10),
			}); err != nil {
				return err
			}
		}
		if drop {
			return rpcerr.New(connect.CodeUnavailable, errFakeStreamDropped)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-wake:
		}
	}
}

// streamBuildEvents sends an event about each of the resource's builds when the stream opens and
// whenever a script changes the build outcome.
func (s *fakeEventService) streamBuildEvents(
	ctx context.Context,
	resourceID string,
	stream eventv1connect.EventServiceStreamEventsServerStream,
) error {
	for {
		s.api.mu.Lock()
		var events []*eventv1.Event
		for _, build := range s.api.platform.builds {
			if build.GetResourceId() == resourceID {
				events = append(events, &eventv1.Event{SubjectType: "build", SubjectId: build.GetId()})
			}
		}
		wake := s.api.platform.events.wake
		s.api.mu.Unlock()
		if err := stream.Send(&eventv1.StreamEventsResponse{Events: events}); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-wake:
		}
	}
}
