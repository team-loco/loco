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

var errFakeCheckFailed = errors.New("fakeapi: event check failed")

// fakeHistoryEvents is how many events exist before a script saves more.
const fakeHistoryEvents = 5

var fakeEventEpoch = time.Date(2026, time.October, 9, 12, 0, 0, 0, time.UTC)

type fakeEvents struct {
	// saved counts the events after the history ones.
	saved int
	// failCheck fails the next follow request with Unavailable; failedOver answers it with reload.
	failCheck, failedOver bool
	// deletedResources makes every event name a resource that no longer exists, so the API names none.
	deletedResources bool
}

func cmdFakeEvents(ts *testscript.TestScript, api *fakeAPI, neg bool, args []string) bool {
	api.mu.Lock()
	defer api.mu.Unlock()
	events := &api.platform.events
	switch args[0] {
	case "save-event":
		requireArgs(ts, neg, args, 1, "fakeapi save-event")
		events.saved++
	case "fail-event-check":
		requireArgs(ts, neg, args, 1, "fakeapi fail-event-check")
		events.failCheck = true
	case "fail-over-events":
		requireArgs(ts, neg, args, 1, "fakeapi fail-over-events")
		events.failedOver = true
	case "delete-event-resources":
		requireArgs(ts, neg, args, 1, "fakeapi delete-event-resources")
		events.deletedResources = true
	default:
		return false
	}
	return true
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
	return int64(fakeHistoryEvents + p.events.saved)
}

func eventMatches(event *eventv1.Event, req *eventv1.ListEventsRequest) bool {
	filter, resourceIDs := req.GetFilter(), req.GetResourceIds()
	started := req.GetStartTime() == nil || !event.GetOccurredAt().AsTime().Before(req.GetStartTime().AsTime())
	inScope := started && req.GetEnvironmentId() == event.GetEnvironmentId() &&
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
	ctx context.Context,
	req *eventv1.ListEventsRequest,
) (*eventv1.ListEventsResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	spec := connect.Spec{Procedure: eventv1connect.EventServiceListEventsProcedure}
	if _, _, err := s.api.authenticate(spec, info.RequestHeader()); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	p := s.api.platform
	if req.GetFollowCursor() != "" {
		return p.newEvents(req)
	}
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
		if eventMatches(event, req) {
			events = append(events, event)
		}
	}
	next := ""
	if seq > 0 {
		next = strconv.FormatInt(seq+1, 10)
	}
	resp := &eventv1.ListEventsResponse{Events: events, NextPageToken: next}
	if req.GetIncludeFollowCursor() {
		// One event behind the newest, as when an event is saved while the list is read.
		resp.FollowCursor = strconv.FormatInt(p.eventCount()-1, 10)
	}
	return resp, nil
}

// newEvents answers a follow request with the next event after its cursor, one per request.
func (p *fakePlatform) newEvents(req *eventv1.ListEventsRequest) (*eventv1.ListEventsResponse, error) {
	if p.events.failCheck {
		p.events.failCheck = false
		return nil, rpcerr.New(connect.CodeUnavailable, errFakeCheckFailed)
	}
	if p.events.failedOver {
		p.events.failedOver = false
		return &eventv1.ListEventsResponse{Reload: true, FollowCursor: strconv.FormatInt(p.eventCount(), 10)}, nil
	}
	cursor, err := strconv.ParseInt(req.GetFollowCursor(), 10, 64)
	if err != nil {
		return nil, rpcerr.New(connect.CodeInvalidArgument, err)
	}
	resp := &eventv1.ListEventsResponse{}
	if cursor < p.eventCount() {
		cursor++
		if event := p.event(cursor); eventMatches(event, req) {
			resp.Events = append(resp.Events, event)
		}
	}
	resp.FollowCursor, resp.More = strconv.FormatInt(cursor, 10), cursor < p.eventCount()
	return resp, nil
}
