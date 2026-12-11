package service

import (
	"errors"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/team-loco/loco/api/events"
	"github.com/team-loco/loco/api/pkg/pgnotify"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	"github.com/team-loco/loco/gen/go/loco/event/v1/eventv1connect"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestListEventsRejectsAnEmptyOrReversedTimeRange(t *testing.T) {
	t.Parallel()
	server := NewEventServer(nil, nil, idleNotifier())
	at := time.Now()
	for _, end := range []time.Time{at, at.Add(-time.Second)} {
		_, err := server.ListEvents(
			t.Context(),
			&eventv1.ListEventsRequest{StartTime: timestamppb.New(at), EndTime: timestamppb.New(end)},
		)
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Fatalf("range error = %v", err)
		}
	}
}

func TestStreamEventsRejectsAnEmptyOrReversedTimeRange(t *testing.T) {
	t.Parallel()
	server := NewEventServer(nil, nil, idleNotifier())
	at := time.Now()
	for _, end := range []time.Time{at, at.Add(-time.Second)} {
		err := server.StreamEvents(t.Context(), &eventv1.StreamEventsRequest{
			WorkspaceId: uuid.NewString(), StartTime: timestamppb.New(at), EndTime: timestamppb.New(end),
		}, eventv1connect.EventServiceStreamEventsServerStream{})
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Fatalf("range error = %v", err)
		}
	}
}

func TestListEventsRejectsAnInvertedRangeOnEndTime(t *testing.T) {
	t.Parallel()
	server := NewEventServer(nil, nil, idleNotifier())
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for _, end := range []time.Time{start, start.Add(-time.Hour)} {
		_, err := server.ListEvents(t.Context(), &eventv1.ListEventsRequest{
			OrgId:     uuid.NewString(),
			StartTime: timestamppb.New(start),
			EndTime:   timestamppb.New(end),
		})
		connectErr, ok := errors.AsType[*connect.Error](err)
		if !ok || connectErr.Code() != connect.CodeInvalidArgument || len(connectErr.Details()) != 1 {
			t.Fatalf("end %v: err = %v, want InvalidArgument with one detail", end, err)
		}
		detail, err := connectproto.UnmarshalErrorDetail(connectErr.Details()[0])
		if err != nil {
			t.Fatal(err)
		}
		violations, ok := detail.(*errdetails.BadRequest)
		if !ok || len(violations.GetFieldViolations()) != 1 {
			t.Fatalf("end %v: detail = %v, want one field violation", end, detail)
		}
		got := violations.GetFieldViolations()[0]
		if got.GetField() != "end_time" || got.GetDescription() != "must be after start_time" {
			t.Errorf("end %v: violation = %v, want end_time: must be after start_time", end, got)
		}
	}
}

// idleNotifier is a notifier that never connects, for servers whose streams the test does not open.
func idleNotifier() *pgnotify.Notifier {
	return pgnotify.New(&pgx.ConnConfig{}, events.EventsChannel, time.Hour)
}
