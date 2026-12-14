package event

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/team-loco/loco/cmd/internal/problemfacts"

	"github.com/team-loco/loco/cmd/loco/cmdutil"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
)

const noEventsMessage = "No events found."

// printer writes events as table rows, each call's rows aligned together, or as one JSON object
// per line.
type printer struct {
	out  io.Writer
	json bool
	// named adds a RESOURCE column with each event's resource slug.
	named  bool
	headed bool
}

// list prints a listing's events: the API's response in JSON, the table oldest first in text.
func (p *printer) list(events []*eventv1.Event) error {
	if p.json {
		return cmdutil.WriteJSON(p.out, &eventv1.ListEventsResponse{Events: events})
	}
	if len(events) == 0 {
		_, err := fmt.Fprintln(p.out, noEventsMessage)
		return err
	}
	slices.Reverse(events)
	return p.print(events)
}

// print writes events in order, the header with the first rows it prints.
func (p *printer) print(events []*eventv1.Event) error {
	if p.json {
		for _, event := range events {
			if err := cmdutil.WriteJSON(p.out, event); err != nil {
				return err
			}
		}
		return nil
	}
	if len(events) == 0 {
		return nil
	}
	var table bytes.Buffer
	w := tabwriter.NewWriter(&table, 0, 4, 2, ' ', 0)
	if !p.headed {
		fmt.Fprintln(w, p.row("TIME", "RESOURCE", "TYPE", "PRODUCER", "MESSAGE"))
		p.headed = true
	}
	for _, event := range events {
		fmt.Fprintln(w, p.row(
			event.GetOccurredAt().AsTime().UTC().Format(time.RFC3339),
			resourceLabel(event),
			event.GetType(),
			event.GetProducer().GetType(),
			messageWithFacts(event),
		))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	for line := range strings.Lines(table.String()) {
		if _, err := fmt.Fprintln(p.out, strings.TrimRight(line, " \n")); err != nil {
			return err
		}
	}
	return nil
}

func (p *printer) row(at, resource, kind, producer, message string) string {
	if !p.named {
		return strings.Join([]string{at, kind, producer, message}, "\t")
	}
	return strings.Join([]string{at, resource, kind, producer, message}, "\t")
}

// resourceLabel is the event's resource slug, its ID once the resource is deleted, or "-" for no resource.
func resourceLabel(event *eventv1.Event) string {
	switch {
	case event.GetResourceSlug() != "":
		return event.GetResourceSlug()
	case event.GetResourceId() != "":
		return event.GetResourceId()
	default:
		return "-"
	}
}

// messageWithFacts is an event's message followed by the exit code and restarts its data carries,
// such as "(exit code 2, 0 restarts, limit 2)".
func messageWithFacts(event *eventv1.Event) string {
	fields := event.GetData().GetFields()
	number := func(key string) *int32 {
		value, ok := fields[key]
		if !ok {
			return nil
		}
		return new(int32(value.GetNumberValue()))
	}
	return problemfacts.Line(
		event.GetMessage(),
		"",
		problemfacts.Text(number("exitCode"), number("restarts"), number("maxRestarts")),
	)
}
