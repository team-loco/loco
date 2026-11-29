package resource

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestWriteEventsJSONPrintsRFC3339Timestamps(t *testing.T) {
	at := time.Date(2026, time.October, 9, 12, 30, 45, 0, time.UTC)
	events := []*eventv1.Event{
		{Type: "Scheduled", Data: eventData("Service cannot be scheduled"), OccurredAt: timestamppb.New(at)},
		{Type: "Pulled", Data: eventData("Service recovered"), OccurredAt: timestamppb.New(at.Add(time.Second))},
	}

	var out bytes.Buffer
	if err := writeEventsJSON(&out, events); err != nil {
		t.Fatalf("writeEventsJSON: %v", err)
	}

	var decoded []map[string]any
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
		t.Fatalf("output is not a JSON array: %v\n%s", err, out.String())
	}
	if len(decoded) != len(events) {
		t.Fatalf("%d items, want %d\n%s", len(decoded), len(events), out.String())
	}
	for i, item := range decoded {
		stamp, ok := item["occurredAt"].(string)
		if !ok {
			t.Fatalf("event %d timestamp = %v, want an RFC 3339 string\n%s", i, item["occurredAt"], out.String())
		}
		parsed, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			t.Fatalf("event %d timestamp %q: %v", i, stamp, err)
		}
		if !parsed.Equal(events[i].GetOccurredAt().AsTime()) {
			t.Fatalf("event %d timestamp = %s, want %s", i, parsed, events[i].GetOccurredAt().AsTime())
		}
	}
}

func TestEventsTableShowsEveryEvent(t *testing.T) {
	agent, api := &eventv1.Producer{Type: "agent"}, &eventv1.Producer{Type: "api"}
	at := time.Date(2026, time.October, 9, 12, 30, 45, 0, time.UTC)
	events := []*eventv1.Event{
		{Type: "Scheduled", Message: "Service cannot be scheduled", Producer: agent, OccurredAt: timestamppb.New(at)},
		{
			Type:       "Pulled",
			Message:    "Service recovered",
			Producer:   agent,
			OccurredAt: timestamppb.New(at.Add(time.Second)),
		},
		{
			Type:       "Started",
			Message:    "Service started",
			Producer:   api,
			OccurredAt: timestamppb.New(at.Add(2 * time.Second)),
		},
	}

	var out bytes.Buffer
	if err := renderEventsTable(&out, events); err != nil {
		t.Fatalf("renderEventsTable: %v", err)
	}
	view := out.String()
	for _, event := range events {
		stamp := event.GetOccurredAt().AsTime().Format(time.RFC3339)
		for _, want := range []string{stamp, event.GetType(), event.GetProducer().GetType(), event.GetMessage()} {
			if !strings.Contains(view, want) {
				t.Errorf("table is missing %q:\n%s", want, view)
			}
		}
	}
}

func TestWriteEventsJSONPrintsAnEmptyArray(t *testing.T) {
	var out bytes.Buffer
	if err := writeEventsJSON(&out, nil); err != nil {
		t.Fatalf("writeEventsJSON: %v", err)
	}
	if got := out.String(); got != "[]\n" {
		t.Fatalf("output = %q, want an empty JSON array", got)
	}
}

func eventData(message string) *structpb.Struct {
	return &structpb.Struct{Fields: map[string]*structpb.Value{"message": structpb.NewStringValue(message)}}
}
