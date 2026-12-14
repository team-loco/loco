package resource

import (
	"errors"
	"strings"
	"testing"
)

func TestEveryStatusTheErrorNamesParses(t *testing.T) {
	t.Parallel()
	_, err := parseOutcome("broken")
	if !errors.Is(err, errUnknownOutcome) {
		t.Fatalf("parse broken: %v, want errUnknownOutcome", err)
	}
	_, named, found := strings.Cut(err.Error(), "use one of ")
	if !found {
		t.Fatalf("error %q names no statuses", err)
	}
	statuses := strings.Split(named, ", ")
	if !strings.Contains(named, "missed") || len(statuses) < 2 {
		t.Fatalf("error names %q, want every outcome including missed", named)
	}
	for _, status := range statuses {
		if _, err := parseOutcome(status); err != nil {
			t.Errorf("status %q from the error: %v", status, err)
		}
	}
}
