package apps

import (
	"context"
	"testing"
	"time"

	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/tests/e2e/platform"
	"google.golang.org/protobuf/encoding/protojson"
)

const (
	deploymentReady = "deployment.ready"
	// followMargin covers two of the CLI's checks for new events, one every 5 seconds.
	followMargin = 10 * time.Second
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
	follower := w.LocoFollow(ctx, t, t.TempDir(), nil, "event", "list", "--follow", "-o", "json")
	var streamed []*eventv1.Event
	awaitStreamed := func(resourceID string) {
		t.Helper()
		timeout := time.After(time.Minute)
		for readyEvents(streamed, resourceID) == 0 {
			select {
			case line, ok := <-follower.Lines:
				if !ok {
					result := <-follower.Done
					t.Fatalf("--follow ended before printing a %s event of resource %s: %v\n%s",
						deploymentReady, resourceID, result.Err, result.Output())
				}
				event := &eventv1.Event{}
				if err := protojson.Unmarshal([]byte(line), event); err != nil {
					t.Fatalf("followed line %q: %v", line, err)
				}
				streamed = append(streamed, event)
			case <-timeout:
				t.Fatalf("--follow printed no %s event of resource %s within a minute", deploymentReady, resourceID)
			}
		}
	}

	// The first service's event is history, so printing it shows the follower has read its history.
	awaitStreamed(firstID)
	deployService(t, w, second)
	secondID := w.ResourceID(t, second)
	awaitStreamed(secondID)
	time.Sleep(followMargin)
	stop()
	for line := range follower.Lines {
		event := &eventv1.Event{}
		if err := protojson.Unmarshal([]byte(line), event); err != nil {
			t.Fatalf("followed line %q: %v", line, err)
		}
		streamed = append(streamed, event)
	}
	<-follower.Done
	for _, id := range []string{firstID, secondID} {
		if got := readyEvents(streamed, id); got != 1 {
			t.Errorf("--follow printed %d %s events of resource %s, want 1", got, deploymentReady, id)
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
	result := w.MustLoco(t, t.TempDir(), "event", "list", name, "-o", "json")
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
