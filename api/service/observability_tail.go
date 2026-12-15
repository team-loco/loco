package service

import (
	"context"
	"fmt"
	"time"

	"connectrpc.com/connect/v2"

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
) (err error) {
	started := time.Now()
	if validationErr := guardrails.ValidateTailRequest(req, started); validationErr != nil {
		return rpcerr.New(connect.CodeInvalidArgument, validationErr)
	}
	scope, params := req.GetScope(), req.GetParams()
	cursor := chClient.NewTailLogCursor(started.Add(-defaultTailLookback))
	if params.GetCursor() != "" {
		if cursor, err = chClient.DecodeTailLogCursor(params.GetCursor()); err != nil {
			return rpcerr.New(connect.CodeInvalidArgument, err)
		}
	} else if params.GetStartTime() != nil {
		cursor.Start = params.GetStartTime().AsTime()
	}
	query, err := s.logQuery(ctx, scope, params.GetQuery())
	if err != nil {
		return err
	}
	if cursor.Start.Before(started.Add(-defaultTailLookback)) {
		cursor.Start, err = s.keptStart(ctx, scope.GetWorkspaceId(), s.platform, logRetention, cursor.Start)
		if err != nil {
			return err
		}
	}
	query.Start, query.Limit = cursor.Start, tailPageSize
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
	ctx, cancel := contextcause.WithTimeout(ctx, s.cfg.MaxTailDuration, "live log tail maximum duration")
	defer cancel()
	defer otelsetup.RecordCancellationCause(ctx)
	// The first poll can find nothing for seconds; open the stream for the client before it.
	if err = sendHeaders(); err != nil {
		return err
	}
	return s.tailLoop(ctx, query, cursor, func(response *observabilityv1.TailLogsResponse) error {
		if contextErr := ctx.Err(); contextErr != nil {
			return contextErr
		}
		return send(response)
	})
}

// tailLoop polls until the tail's deadline or the client goes away, both of which end the stream
// cleanly, and sends an empty batch when a poll finds nothing new for a while.
func (s *ObservabilityServer) tailLoop(
	ctx context.Context,
	query chClient.LogQuery,
	cursor *chClient.TailLogCursor,
	send func(*observabilityv1.TailLogsResponse) error,
) error {
	ticker := time.NewTicker(tailPollInterval)
	defer ticker.Stop()
	lastSent := time.Now()
	for {
		var sendErr error
		sent, err := s.pollTailLogs(ctx, query, cursor, func(response *observabilityv1.TailLogsResponse) error {
			sendErr = send(response)
			return sendErr
		})
		if sendErr != nil {
			return sendErr
		}
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return fmt.Errorf("poll tail logs: %w", err)
		}
		if sent > 0 {
			lastSent = time.Now()
		} else if time.Since(lastSent) >= tailHeartbeatInterval {
			if err := send(&observabilityv1.TailLogsResponse{Cursor: cursor.Encode()}); err != nil {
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
	cursor *chClient.TailLogCursor,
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
			return sent, err
		}
		if len(page.Entries) > 0 {
			cursor.Advance(page)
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
