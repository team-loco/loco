package event

import (
	"testing"

	"google.golang.org/protobuf/types/known/structpb"

	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
)

func TestMessageWithFacts(t *testing.T) {
	data, err := structpb.NewStruct(map[string]any{"exitCode": 2, "restarts": 0, "maxRestarts": 2})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		event *eventv1.Event
		want  string
	}{
		{
			"exit code and restarts",
			&eventv1.Event{Message: "A replica restarted.", Data: data},
			"A replica restarted. (exit code 2, 0 restarts, limit 2)",
		},
		{"no facts", &eventv1.Event{Message: "Recovered"}, "Recovered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := messageWithFacts(tc.event); got != tc.want {
				t.Fatalf("messageWithFacts = %q, want %q", got, tc.want)
			}
		})
	}
}
