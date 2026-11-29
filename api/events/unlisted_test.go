package events_test

import (
	"testing"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
)

func TestObserveRejectsTypesOutsideTypes(t *testing.T) {
	for _, name := range []string{"made.up", audit.WebhookCreated} {
		if err := events.Observe(t.Context(), nil, events.Observation{Type: name}); err == nil {
			t.Errorf("Observe(%q) succeeded", name)
		}
	}
}
