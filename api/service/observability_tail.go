package service

import (
	"context"
	"fmt"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/pkg/guardrails"
	"github.com/team-loco/loco/api/pkg/tracing"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/gen/go/loco/observability/v1/observabilityv1connect"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/contextcause"
	"github.com/team-loco/loco/internal/otelsetup"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	defaultTailLookback   = 2 * time.Second
	tailHeartbeatInterval = 5 * time.Second
	tailPollInterval      = 2 * time.Second
	tailPageSize          = 1000
	logsTailPollSpan      = "logs.tail.poll"
)

func (s *ObservabilityServer) TailLogs(
	ctx context.Context,
	req *observabilityv1.TailLogsRequest,
	stream observabilityv1connect.ObservabilityServiceTailLogsServerStream,
) (err error) {
	return s.tailLogs(ctx, req, stream.SendHeaders, stream.Send)
}

func (s *ObservabilityServer) tailLogs(
	ctx context.Context,
	req *observabilityv1.TailLogsRequest,
	sendHeaders func() error,
	send func(*observabilityv1.TailLogsResponse) error,
) error {
	started := time.Now()
	scope, params := req.GetScope(), req.GetParams()
	if err := guardrails.ValidateTail(scope, params.GetStartTime(), started); err != nil {
		return rpcerr.New(connect.CodeInvalidArgument, err)
	}
	cursor, err := tailCursor(chClient.TailLogs, params.GetCursor(), params.GetStartTime(), started)
	if err != nil {
		return err
	}
	query, err := s.logQuery(ctx, scope, params.GetQuery())
	if err != nil {
		return err
	}
	query.Limit = tailPageSize
	return s.tail(ctx, scope, logRetention, cursor, sendHeaders, func(ctx context.Context) error {
		return tailLoop(
			ctx,
			func(ctx context.Context) (int, error) {
				return s.pollTailLogs(ctx, query, cursor, func(response *observabilityv1.TailLogsResponse) error {
					if contextErr := ctx.Err(); contextErr != nil {
						return contextErr
					}
					return send(response)
				})
			},
			func() error { return send(&observabilityv1.TailLogsResponse{Cursor: cursor.Encode()}) },
		)
	})
}

// tailCursor decodes encoded, or starts a cursor at start or shortly before started.
func tailCursor(
	table chClient.TailTable,
	encoded string,
	start *timestamppb.Timestamp,
	started time.Time,
) (*chClient.TailCursor, error) {
	if encoded != "" {
		cursor, err := chClient.DecodeTailCursor(encoded, table, started)
		if err != nil {
			return nil, rpcerr.New(connect.CodeInvalidArgument, err)
		}
		return cursor, nil
	}
	cursor := chClient.NewTailCursor(table, started.Add(-defaultTailLookback))
	if start != nil {
		cursor.Start = start.AsTime()
	}
	return cursor, nil
}

// tail keeps cursor within the scope's retention of signal, then runs a tail for as long as the
// caller may read the scope, up to the tail's maximum duration.
func (s *ObservabilityServer) tail(
	ctx context.Context,
	scope *observabilityv1.Scope,
	signal retentionSignal,
	cursor *chClient.TailCursor,
	sendHeaders func() error,
	run func(context.Context) error,
) (err error) {
	if cursor.Start.Before(time.Now().Add(-defaultTailLookback)) {
		cursor.Start, err = s.keptStart(ctx, scope.GetWorkspaceId(), s.platform, signal, cursor.Start)
		if err != nil {
			return err
		}
	}
	ctx, stop, err := auth.GuardStream(ctx, func(check context.Context) error {
		return s.authorizeRead(check, scope)
	})
	if err != nil {
		return err
	}
	defer func() {
		if authErr := stop(); authErr != nil {
			err = authErr
		}
	}()
	ctx, cancel := contextcause.WithTimeout(ctx, s.cfg.MaxTailDuration, "live tail maximum duration")
	defer cancel()
	defer otelsetup.RecordCancellationCause(ctx)
	// The first poll can find nothing for seconds; open the stream for the client before it.
	if err = sendHeaders(); err != nil {
		return err
	}
	return run(ctx)
}

// tailLoop polls until the tail's deadline or the client goes away, both of which end the stream
// cleanly, and sends a heartbeat when polls send nothing for a while.
func tailLoop(
	ctx context.Context,
	poll func(context.Context) (int, error),
	heartbeat func() error,
) error {
	ticker := time.NewTicker(tailPollInterval)
	defer ticker.Stop()
	lastSent := time.Now()
	for {
		sent, err := poll(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		if sent > 0 {
			lastSent = time.Now()
		} else if time.Since(lastSent) >= tailHeartbeatInterval {
			if err := heartbeat(); err != nil {
				return err
			}
			lastSent = time.Now()
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// pollTailLogs sends each page of rows the cursor has not delivered as one batch with the cursor
// past it, and settles the cursor once it has read every page.
func (s *ObservabilityServer) pollTailLogs(
	ctx context.Context,
	query chClient.LogQuery,
	cursor *chClient.TailCursor,
	send func(*observabilityv1.TailLogsResponse) error,
) (int, error) {
	started := time.Now()
	var sent int
	for {
		if err := ctx.Err(); err != nil {
			return sent, err
		}
		readCtx, span := tracing.StartLinked(ctx, logsTailPollSpan)
		page, err := s.clickhouse.QueryTailLogPage(readCtx, query, cursor)
		tracing.EndLive(ctx, span, err)
		if err != nil {
			return sent, fmt.Errorf("poll tail logs: %w", err)
		}
		if len(page.Entries) > 0 {
			cursor.Advance(page.TailPage)
			if err := send(
				&observabilityv1.TailLogsResponse{Entries: page.Entries, Cursor: cursor.Encode()},
			); err != nil {
				return sent, err
			}
			sent += len(page.Entries)
		}
		if !page.More {
			cursor.Settle(started, time.Now())
			return sent, nil
		}
	}
}

const (
	tracesTailPollSpan = "traces.tail.poll"
	// tailTraceHold is how long a trace tail holds a trace after it first reads one of its spans, so
	// that more of its spans, the root usually last, are stored before the tail sends it.
	tailTraceHold = 5 * time.Second
	// tailMaxHeldPages caps the pages of traces a tail holds; reading a backlog sends the oldest page
	// early instead of holding more.
	tailMaxHeldPages = 4
	// tailTraceFuture is how far past the send time a trace's spans may be stamped and still count
	// in its summary, for senders whose clocks run ahead.
	tailTraceFuture = time.Hour
)

func (s *ObservabilityServer) TailTraces(
	ctx context.Context,
	req *observabilityv1.TailTracesRequest,
	stream observabilityv1connect.ObservabilityServiceTailTracesServerStream,
) error {
	started := time.Now()
	scope := req.GetScope()
	if err := guardrails.ValidateTail(scope, req.GetStartTime(), started); err != nil {
		return rpcerr.New(connect.CodeInvalidArgument, err)
	}
	cursor, err := tailCursor(chClient.TailTraces, req.GetCursor(), req.GetStartTime(), started)
	if err != nil {
		return err
	}
	filter, err := s.traceFilter(ctx, scope, req.GetQuery())
	if err != nil {
		return err
	}
	return s.tail(ctx, scope, traceRetention, cursor, stream.SendHeaders, func(ctx context.Context) error {
		t := newTraceTail(s.clickhouse, scope, filter, cursor, stream.Send)
		return tailLoop(
			ctx,
			func(ctx context.Context) (int, error) { return t.poll(ctx, time.Now()) },
			t.heartbeat,
		)
	})
}

// traceTail holds each trace a tail reads a first span of for tailTraceHold, then sends its summary.
type traceTail struct {
	clickhouse *chClient.Client
	scope      *observabilityv1.Scope
	filter     chClient.TraceFilter
	cursor     *chClient.TailCursor
	held       []heldTraces
	// sent is the cursor of the last batch sent.
	sent     string
	send     func(*observabilityv1.TailTracesResponse) error
	lastSent time.Time
}

// newTraceTail starts a tail of scope's traces from cursor that sends its batches with send.
func newTraceTail(
	clickhouse *chClient.Client,
	scope *observabilityv1.Scope,
	filter chClient.TraceFilter,
	cursor *chClient.TailCursor,
	send func(*observabilityv1.TailTracesResponse) error,
) *traceTail {
	return &traceTail{
		clickhouse: clickhouse, scope: scope, filter: filter, cursor: cursor,
		sent: cursor.Encode(), send: send, lastSent: time.Now(),
	}
}

// heldTraces are the traces one page of spans showed first, and the cursor past that page.
type heldTraces struct {
	ids    []string
	start  time.Time
	cursor string
	read   time.Time
}

// poll reads every span the cursor has not delivered, a page at a time, on a clock that starts at
// now. After each page it sends the held pages that are due, and a heartbeat when nothing was sent
// for tailHeartbeatInterval. It returns the messages sent.
func (t *traceTail) poll(ctx context.Context, now time.Time) (int, error) {
	var sent int
	pollStarted := time.Now()
	clock := func() time.Time { return now.Add(time.Since(pollStarted)) }
	for {
		if err := ctx.Err(); err != nil {
			return sent, err
		}
		readCtx, span := tracing.StartLinked(ctx, tracesTailPollSpan)
		page, err := t.clickhouse.QueryTailTracePage(readCtx, t.scope, t.cursor, tailPageSize)
		tracing.EndLive(ctx, span, err)
		if err != nil {
			return sent, fmt.Errorf("poll tail traces: %w", err)
		}
		start := t.cursor.Start
		t.cursor.Advance(page.TailPage)
		if len(page.TraceIDs) > 0 {
			t.held = append(t.held, heldTraces{
				ids: page.TraceIDs, start: start, cursor: t.cursor.Encode(), read: clock(),
			})
		}
		released, err := t.release(ctx, clock())
		sent += released
		if err != nil {
			return sent, err
		}
		if !page.More {
			t.cursor.Settle(now, time.Now())
			return sent, nil
		}
		if released == 0 && time.Since(t.lastSent) >= tailHeartbeatInterval {
			if err := t.heartbeat(); err != nil {
				return sent, err
			}
			sent++
		}
	}
}

// due reports whether the oldest held page is sent at now: more than tailMaxHeldPages are held, or
// it was read tailTraceHold before now.
func (t *traceTail) due(now time.Time) bool {
	if len(t.held) == 0 {
		return false
	}
	return len(t.held) > tailMaxHeldPages || now.Sub(t.held[0].read) >= tailTraceHold
}

// release sends the summaries of the held traces that are due and match the query, each batch with
// the cursor past the page that read them.
func (t *traceTail) release(ctx context.Context, now time.Time) (int, error) {
	var sent int
	for t.due(now) {
		batch := t.held[0]
		response, err := t.clickhouse.ListTraces(ctx, &observabilityv1.ListTracesRequest{
			Scope: t.scope,
			Params: &observabilityv1.ListTracesParams{
				StartTime: timestamppb.New(batch.start),
				EndTime:   timestamppb.New(time.Now().Add(tailTraceFuture)),
				TraceIds:  batch.ids,
				OrderBy:   observabilityv1.TraceOrder_TRACE_ORDER_START_TIME,
			},
		}, t.filter, int32(len(batch.ids)))
		if err != nil {
			return sent, fmt.Errorf("summarize tail traces: %w", err)
		}
		t.held, t.sent = t.held[1:], batch.cursor
		if len(response.GetSummaries()) == 0 {
			continue
		}
		if err := t.send(&observabilityv1.TailTracesResponse{
			Summaries: response.GetSummaries(),
			Cursor:    batch.cursor,
		}); err != nil {
			return sent, err
		}
		t.lastSent = time.Now()
		sent++
	}
	return sent, nil
}

// heartbeat sends an empty batch with the cursor a tail resumed now starts from: the live one once
// nothing is held.
func (t *traceTail) heartbeat() error {
	cursor := t.sent
	if len(t.held) == 0 {
		cursor = t.cursor.Encode()
	}
	if err := t.send(&observabilityv1.TailTracesResponse{Cursor: cursor}); err != nil {
		return err
	}
	t.lastSent = time.Now()
	return nil
}
