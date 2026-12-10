package apps

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/tests/e2e/platform"
	"google.golang.org/protobuf/encoding/protojson"
)

const (
	deploymentReady = "deployment.ready"
	// streamMargin covers the API's one-second event stream poll.
	streamMargin = 5 * time.Second
)

// TestEventsCLI lists one resource's events and follows the workspace's through the CLI.
func TestEventsCLI(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const first, second = "e2e-events", "e2e-events-next"
	deployService(t, w, first)
	firstID := w.ResourceID(t, first)

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	followed := make(chan platform.CLIResult, 1)
	go func() {
		followed <- w.Loco(ctx, t.TempDir(), nil, "events", "list", "--follow", "-o", "json")
	}()
	deployService(t, w, second)
	secondID := w.ResourceID(t, second)
	platform.Eventually(t, time.Minute, second+" to have a "+deploymentReady+" event", func(context.Context) error {
		if readyEvents(listedEvents(t, w, second), secondID) == 0 {
			return errors.New("no " + deploymentReady + " event")
		}
		return nil
	})
	time.Sleep(streamMargin)
	stop()
	result := <-followed

	var streamed []*eventv1.Event
	for line := range strings.Lines(result.Stdout) {
		event := &eventv1.Event{}
		if err := protojson.Unmarshal([]byte(line), event); err != nil {
			t.Fatalf("followed line %q: %v\n%s", line, err, result.Stderr)
		}
		streamed = append(streamed, event)
	}
	for _, id := range []string{firstID, secondID} {
		if got := readyEvents(streamed, id); got != 1 {
			t.Errorf("--follow printed %d %s events of resource %s, want 1:\n%s",
				got, deploymentReady, id, result.Output())
		}
	}

	for _, event := range listedEvents(t, w, first) {
		if event.GetResourceId() != firstID {
			t.Errorf("events list %s printed an event of resource %s", first, event.GetResourceId())
		}
	}
}

func deployService(t *testing.T, w *platform.Workspace, name string) {
	t.Helper()
	dir := t.TempDir()
	service := platform.ImageService(p.PublicImage)
	platform.WriteLocoFile(t, dir, locofile.File{Partial: name, Services: map[string]locofile.Service{name: service}})
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
}

func listedEvents(t *testing.T, w *platform.Workspace, name string) []*eventv1.Event {
	t.Helper()
	result := w.MustLoco(t, t.TempDir(), "events", "list", name, "-o", "json")
	listed := &eventv1.ListEventsResponse{}
	if err := protojson.Unmarshal([]byte(result.Stdout), listed); err != nil {
		t.Fatalf("events list %s: %v\n%s", name, err, result.Output())
	}
	return listed.GetEvents()
}

func readyEvents(events []*eventv1.Event, resourceID string) int {
	count := 0
	for _, event := range events {
		if event.GetType() == deploymentReady && event.GetResourceId() == resourceID {
			count++
		}
	}
	return count
}
