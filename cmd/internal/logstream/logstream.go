package logstream

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/team-loco/loco/internal/logquery"
	"github.com/team-loco/loco/internal/rpc"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/gen/go/loco/observability/v1/observabilityv1connect"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	MaxRange     = 24 * time.Hour
	retryBackoff = 2 * time.Second
)

// Filter selects the logs in Scope that match Query.
type Filter struct {
	Scope *observabilityv1.Scope
	Query string
}

func BuildFilter(workspaceID, buildID string) Filter {
	return Filter{Scope: &observabilityv1.Scope{WorkspaceId: workspaceID}, Query: "build:" + logquery.Quote(buildID)}
}

type Emit func(entry *observabilityv1.LogEntry) error

type Client struct {
	Observability observabilityv1connect.ObservabilityServiceClient
}

type Window struct {
	Start  time.Time
	End    time.Time
	Limit  int32
	Follow bool
}

func (c *Client) Stream(ctx context.Context, filter Filter, window Window, emit Emit) error {
	since := window.Start
	tracked := func(entry *observabilityv1.LogEntry) error {
		if ts := entry.GetTimestamp().AsTime(); ts.After(since) {
			since = ts
		}
		return emit(entry)
	}
	err := c.Backfill(ctx, filter, window.Start, window.End, window.Limit, tracked)
	if err != nil {
		return err
	}
	if !window.Follow {
		return nil
	}
	return c.Tail(ctx, filter, since, emit)
}

func (c *Client) Backfill(
	ctx context.Context,
	filter Filter,
	start, end time.Time,
	limit int32,
	emit Emit,
) error {
	if end.Sub(start) > MaxRange {
		start = end.Add(-MaxRange)
	}
	entries, err := c.query(ctx, filter, start, end, limit)
	if err != nil {
		return err
	}

	if limit > 0 {
		// The newest-first query returns tied timestamps with the later line first; reversing puts it last.
		slices.Reverse(entries)
	}
	slices.SortStableFunc(entries, compareEntries)
	if limit > 0 && len(entries) > int(limit) {
		entries = entries[len(entries)-int(limit):]
	}
	for _, entry := range entries {
		if err := emit(entry); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) query(
	ctx context.Context,
	filter Filter,
	start, end time.Time,
	limit int32,
) ([]*observabilityv1.LogEntry, error) {
	order := observabilityv1.LogOrder_LOG_ORDER_OLDEST_FIRST
	if limit > 0 {
		order = observabilityv1.LogOrder_LOG_ORDER_NEWEST_FIRST
	}
	startTime := timestamppb.New(start)
	endTime := timestamppb.New(end)
	var entries []*observabilityv1.LogEntry
	pageToken := ""
	for {
		req := &observabilityv1.QueryLogsRequest{
			Scope: filter.Scope,
			Params: &observabilityv1.QueryLogsParams{
				Query:     filter.Query,
				StartTime: startTime,
				EndTime:   endTime,
				PageToken: pageToken,
				Order:     order,
			},
		}

		resp, err := c.Observability.QueryLogs(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("query logs: %w", err)
		}
		page := resp.GetEntries()
		entries = append(entries, page...)
		pageToken = resp.GetNextPageToken()
		if pageToken == "" || (limit > 0 && len(entries) >= int(limit)) {
			return entries, nil
		}
	}
}

// Tail follows the logs after since until ctx ends, resuming each dropped stream from the last batch's cursor.
func (c *Client) Tail(ctx context.Context, filter Filter, since time.Time, emit Emit) error {
	// The backfill printed the lines up to since.
	fresh := func(entry *observabilityv1.LogEntry) error {
		if !entry.GetTimestamp().AsTime().After(since) {
			return nil
		}
		return emit(entry)
	}
	req := &observabilityv1.TailLogsRequest{
		Scope:  filter.Scope,
		Params: &observabilityv1.TailLogsParams{Query: filter.Query, StartTime: timestamppb.New(since)},
	}
	for {
		err := c.receive(ctx, req, fresh)
		if stopped(ctx) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("tail logs: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(retryBackoff):
		}
	}
}

// receive passes the lines of one TailLogs stream to emit until it drops, moving req to the cursor of each batch
// it passed on.
func (c *Client) receive(ctx context.Context, req *observabilityv1.TailLogsRequest, emit Emit) error {
	stream, err := c.Observability.TailLogs(ctx, req)
	if err != nil {
		return rpc.UnlessDropped(err)
	}
	for {
		msg, err := stream.Receive()
		if err != nil {
			return rpc.UnlessDropped(errors.Join(err, stream.Close()))
		}
		for _, entry := range msg.GetEntries() {
			if err := emit(entry); err != nil {
				return errors.Join(err, stream.Close())
			}
		}
		if msg.GetCursor() != "" {
			req.Params.StartTime, req.Params.Cursor = nil, msg.GetCursor()
		}
	}
}

func compareEntries(a, b *observabilityv1.LogEntry) int {
	at := a.GetTimestamp().AsTime()
	bt := b.GetTimestamp().AsTime()
	return at.Compare(bt)
}

func stopped(ctx context.Context) bool {
	return ctx.Err() != nil
}

func TrimNewline(body string) string {
	return strings.TrimRight(body, "\r\n")
}
