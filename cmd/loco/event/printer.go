package event

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/team-loco/loco/cmd/loco/cmdutil"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
)

const noEventsMessage = "No events found."

// printer writes events as table rows, each call's rows aligned together, or as one JSON object
// per line.
type printer struct {
	out  io.Writer
	json bool
	// resources names each event's resource in a RESOURCE column; nil leaves the column out.
	resources *cmdutil.ResourceNames
	headed    bool
}

// list prints a listing's events: the API's response in JSON, the table oldest first in text.
func (p *printer) list(ctx context.Context, events []*eventv1.Event) error {
	if p.json {
		return cmdutil.WriteJSON(p.out, &eventv1.ListEventsResponse{Events: events})
	}
	if len(events) == 0 {
		_, err := fmt.Fprintln(p.out, noEventsMessage)
		return err
	}
	slices.Reverse(events)
	return p.print(ctx, events)
}

// print writes events in order, the header with the first rows it prints.
func (p *printer) print(ctx context.Context, events []*eventv1.Event) error {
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
		resource := ""
		if p.resources != nil {
			var err error
			if resource, err = p.resources.Slug(ctx, event.GetResourceId()); err != nil {
				return err
			}
		}
		fmt.Fprintln(w, p.row(
			event.GetOccurredAt().AsTime().UTC().Format(time.RFC3339),
			resource,
			event.GetType(),
			event.GetProducer().GetType(),
			event.GetMessage(),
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
	if p.resources == nil {
		return strings.Join([]string{at, kind, producer, message}, "\t")
	}
	return strings.Join([]string{at, resource, kind, producer, message}, "\t")
}
