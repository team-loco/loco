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
	// committed counts the events after the history ones; published lists their seqs in the order
	// they were published, which is the order StreamEvents sends them.
	committed int
	published []int64
	// drop ends the open stream with Unavailable after it sends what it has.
	drop bool
	// wake closes when an event is published or the stream is dropped.
	wake chan struct{}
	// cursors holds the cursor of each StreamEvents request.
	cursors []string
	// deletedResources makes every event name a resource that no longer exists, so the API names none.
	deletedResources bool
}

func cmdFakeEvents(ts *testscript.TestScript, api *fakeAPI, neg bool, args []string) bool {
	api.mu.Lock()
	defer api.mu.Unlock()
	events := &api.platform.events
	switch args[0] {
	case "publish-event":
		// publish-event [seq] commits and publishes the next event, or publishes event seq.
		if neg || len(args) > 2 {
			ts.Fatalf("usage: fakeapi publish-event [seq]")
		}
		seq := int64(fakeHistoryEvents + events.committed + 1)
		if len(args) == 2 {
			var err error
			if seq, err = strconv.ParseInt(args[1], 10, 64); err != nil {
				ts.Fatalf("fakeapi publish-event: %v", err)
			}
		}
		events.committed = max(events.committed, int(seq)-fakeHistoryEvents)
		events.published = append(events.published, seq)
		events.notify()
	case "commit-event":
		requireArgs(ts, neg, args, 1, "fakeapi commit-event")
		events.committed++
	case "delete-event-resources":
		requireArgs(ts, neg, args, 1, "fakeapi delete-event-resources")
		events.deletedResources = true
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
	resourceID, slug := "", ""
	if len(p.resources) > 0 {
		resource := p.resources[int(seq-1)%len(p.resources)]
		resourceID, slug = resource.GetId(), resource.GetSlug()
	}
	if p.events.deletedResources {
		slug = ""
	}
	return &eventv1.Event{
		Id: fmt.Sprintf("event-id-%d", seq), Seq: seq, Type: fmt.Sprintf("event-%d", seq),
		Message: p.message, Producer: &eventv1.Producer{Type: "agent"}, RequestId: fmt.Sprintf("request-%d", seq),
		ResourceId: resourceID, ResourceSlug: slug, EnvironmentId: fakeEnvironmentID,
		OccurredAt: timestamppb.New(fakeEventEpoch.Add(time.Duration(seq) * time.Minute)),
	}
}

func (p *fakePlatform) eventCount() int64 {
	return int64(fakeHistoryEvents + p.events.committed)
}

// streamCount is how many events have a stream position.
func (p *fakePlatform) streamCount() int64 {
	return int64(fakeHistoryEvents + len(p.events.published))
}

// streamed returns the event at stream position, counting from 1.
func (p *fakePlatform) streamed(position int64) *eventv1.Event {
	if position <= fakeHistoryEvents {
		return p.event(position)
	}
	return p.event(p.events.published[position-fakeHistoryEvents-1])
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
	cursor := strconv.FormatInt(p.streamCount()-1, 10)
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
		for ; position < p.streamCount(); position++ {
			event := p.streamed(position + 1)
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
