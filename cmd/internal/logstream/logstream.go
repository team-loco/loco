package logstream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/team-loco/loco/internal/logquery"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/gen/go/loco/observability/v1/observabilityv1connect"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	MaxRange      = 24 * time.Hour
	overlapWindow = 5 * time.Second
	retryBackoff  = 2 * time.Second

	entryKeyFields = 8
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

func (c *Client) Tail(ctx context.Context, filter Filter, since time.Time, emit Emit) error {
	seen := newOverlap(since)
	for {
		start := timestamppb.New(seen.latest)
		req := &observabilityv1.TailLogsRequest{
			Scope: filter.Scope,
			Params: &observabilityv1.TailLogsParams{
				Query:     filter.Query,
				StartTime: start,
			},
		}

		stream, err := c.Observability.TailLogs(ctx, req)
		if err != nil {
			return tailError(ctx, err)
		}
		var receiveErr error
		for {
			msg, err := stream.Receive()
			if err != nil {
				receiveErr = err
				break
			}
			entry := msg.GetEntry()
			if entry == nil || !seen.fresh(entry) {
				continue
			}
			if emitErr := emit(entry); emitErr != nil {
				closeErr := stream.Close()
				return errors.Join(emitErr, closeErr)
			}
		}
		if errors.Is(receiveErr, io.EOF) {
			receiveErr = nil
		}
		streamErr := receiveErr
		closeErr := stream.Close()
		if stopped(ctx) {
			return nil
		}
		if streamErr != nil {
			joined := errors.Join(streamErr, closeErr)
			return tailError(ctx, joined)
		}
		timer := time.NewTimer(retryBackoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

func tailError(ctx context.Context, err error) error {
	if stopped(ctx) {
		return nil
	}
	return fmt.Errorf("tail logs: %w", err)
}

type overlap struct {
	after  time.Time
	latest time.Time
	keys   map[string]time.Time
}

func newOverlap(since time.Time) *overlap {
	return &overlap{after: since, latest: since, keys: map[string]time.Time{}}
}

func entryKey(entry *observabilityv1.LogEntry) string {
	ts := entry.GetTimestamp().AsTime()
	attributes := entry.GetResourceAttributes()
	stamp := ts.Format(time.RFC3339Nano)
	parts := make([]string, 0, len(attributes)+entryKeyFields)
	parts = append(parts, stamp, entry.GetResourceId(), entry.GetLevel().String())
	for _, name := range slices.Sorted(maps.Keys(attributes)) {
		parts = append(parts, name+"="+attributes[name])
	}
	logAttributes := entry.GetLogAttributes()
	for _, name := range slices.Sorted(maps.Keys(logAttributes)) {
		parts = append(parts, name+"="+logAttributes[name])
	}
	parts = append(parts, entry.GetTraceId(), entry.GetSpanId())
	parts = append(parts, entry.GetScopeName(), entry.GetScopeVersion(), entry.GetBody())
	return strings.Join(parts, "\x00")
}

func (o *overlap) fresh(entry *observabilityv1.LogEntry) bool {
	ts := entry.GetTimestamp().AsTime()
	if !ts.After(o.after) {
		return false
	}
	key := entryKey(entry)
	if _, ok := o.keys[key]; ok {
		return false
	}
	o.keys[key] = ts
	if ts.After(o.latest) {
		o.latest = ts
	}
	horizon := ts.Add(-overlapWindow)
	for k, seenAt := range o.keys {
		if seenAt.Before(horizon) {
			delete(o.keys, k)
		}
	}
	return true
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
