package service

import (
	"context"
	"fmt"
	"maps"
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
	tailPageSize          = 100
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
	query, err := s.logQuery(ctx, req)
	if err != nil {
		return err
	}
	query.Start, query.Limit = started.Add(-defaultTailLookback), tailPageSize
	if start := req.GetStartTime(); start != nil {
		query.Start, err = s.keptStart(ctx, req.GetWorkspaceId(), s.platform, logRetention, start.AsTime())
		if err != nil {
			return err
		}
	}
	ctx, stop, err := auth.GuardStream(ctx, func(check context.Context) error {
		return s.authorizeRead(
			check, req.GetWorkspaceId(), s.platform, req.GetEnvironmentId(), req.GetResourceIds(),
		)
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
	return s.tailLoop(ctx, query, func(response *observabilityv1.TailLogsResponse) error {
		if contextErr := ctx.Err(); contextErr != nil {
			return contextErr
		}
		return send(response)
	})
}

// tailLoop polls until the tail's deadline or the client goes away, both of which end the stream
// cleanly, and sends a heartbeat when a poll finds nothing new for a while.
func (s *ObservabilityServer) tailLoop(
	ctx context.Context,
	query chClient.LogQuery,
	send func(*observabilityv1.TailLogsResponse) error,
) error {
	ticker := time.NewTicker(tailPollInterval)
	defer ticker.Stop()
	lastHeartbeat := time.Now()
	cursor := chClient.TailLogCursor{}
	for {
		var sendErr error
		sent, err := s.pollTailLogs(ctx, query, cursor, func(entry *observabilityv1.LogEntry) error {
			sendErr = send(&observabilityv1.TailLogsResponse{
				Event: &observabilityv1.TailLogsResponse_Entry{Entry: entry},
			})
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
		if sent == 0 && time.Since(lastHeartbeat) >= tailHeartbeatInterval {
			if err := send(&observabilityv1.TailLogsResponse{
				Event: &observabilityv1.TailLogsResponse_Heartbeat{
					Heartbeat: &observabilityv1.Heartbeat{Timestamp: timestamppb.Now()},
				},
			}); err != nil {
				return err
			}
			lastHeartbeat = time.Now()
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// pollTailLogs sends every page of rows the cursor has not seen and advances the cursor only past
// the pages it sent.
func (s *ObservabilityServer) pollTailLogs(
	ctx context.Context,
	query chClient.LogQuery,
	cursor chClient.TailLogCursor,
	send func(*observabilityv1.LogEntry) error,
) (int, error) {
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
		for _, entry := range page.Entries {
			if err := send(entry); err != nil {
				return sent, err
			}
			sent++
		}
		maps.Copy(cursor, page.Blocks)
		if !page.More {
			return sent, nil
		}
	}
}
