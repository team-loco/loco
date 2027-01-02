package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/agent/pkg/applier"
	"github.com/team-loco/loco/agent/pkg/reconciler"
	"github.com/team-loco/loco/agent/pkg/rpcretry"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	"github.com/team-loco/loco/gen/go/loco/agent/v1/agentv1connect"
)

// silentHeartbeats is how many heartbeat intervals the agent waits for a message from the API before it
// opens a new stream. The API answers with a HeartbeatAck while it handles what the agent sends.
const silentHeartbeats = 3

// emptyEnvironmentChunk matches the list limit of the EmptyEnvironments message.
const emptyEnvironmentChunk = 1000

var (
	errAPISilent  = errors.New("the API stopped sending on the sync stream")
	errAPIUnheard = errors.New("the API has not answered on the sync stream; " +
		"a proxy or tunnel between the agent and the API may not carry two-way HTTP/2 streams")
	errStreamClosed = errors.New("the API closed the sync stream")
)

func (a *Agent) runSync(ctx context.Context) error {
	return a.reconnectLoop(ctx, a.syncLoop)
}

func (a *Agent) reconnectLoop(ctx context.Context, attempt func(context.Context) error) error {
	backoff := newReconnectBackoff(a.cfg)
	for {
		started := time.Now()
		err := attempt(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !rpcretry.Retryable(err) {
			return fmt.Errorf("sync stream: %w", err)
		}

		elapsed := time.Since(started)
		if elapsed >= a.cfg.HealthyStreamDuration {
			backoff = newReconnectBackoff(a.cfg)
		}
		a.stats.reconnects.Add(1)
		delay := backoff.Step()
		slog.WarnContext(ctx, "sync stream error, reconnecting", "error", err, "delay", delay)

		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

type syncSession struct {
	buildStartSequence atomic.Uint64
	stream             agentv1connect.AgentServiceSyncClientStream
	outbound           chan *agentv1.SyncRequest
	done               <-chan struct{}
}

func (ss *syncSession) enqueue(msg *agentv1.SyncRequest) {
	select {
	case ss.outbound <- msg:
	case <-ss.done:
	}
}

// sendLoop sends the outbound messages until ctx, the session's context, ends or a send fails.
func (ss *syncSession) sendLoop(ctx context.Context, endSession, endStream context.CancelCauseFunc) {
	for {
		select {
		case <-ctx.Done():
			return
		case msg := <-ss.outbound:
			err := ss.stream.Send(msg)
			if errors.Is(err, io.EOF) {
				// The stream stays open for Receive to read the server's final status.
				endSession(errStreamClosed)
				return
			}
			if err != nil {
				endStream(fmt.Errorf("send sync message: %w", err))
				return
			}
		}
	}
}

func (a *Agent) syncLoop(ctx context.Context) (result error) {
	streamCtx, endStream := context.WithCancelCause(ctx)
	defer endStream(fmt.Errorf("sync stream completed: %w", context.Canceled))

	stream, err := a.client.Sync(streamCtx)
	if err != nil {
		endStream(fmt.Errorf("opening sync stream failed: %w: %w", err, context.Canceled))
		return err
	}

	// The session's work also ends when the API closes the stream, before its final status is read.
	sessionCtx, endSession := context.WithCancelCause(streamCtx)
	session := &syncSession{
		stream:   stream,
		outbound: make(chan *agentv1.SyncRequest, a.cfg.SyncOutboundBuffer),
		done:     sessionCtx.Done(),
	}
	reconcilerConfig := reconciler.Config{
		Workers:        a.cfg.ReconcileWorkers,
		RetryBaseDelay: a.cfg.ReconcileRetryBaseDelay,
		RetryMaxDelay:  a.cfg.ReconcileRetryMaxDelay,
	}
	rec := reconciler.New(a.applier, func(applied *agentv1.Applied) {
		a.stats.recordApplied(applied)
		session.enqueue(&agentv1.SyncRequest{Message: &agentv1.SyncRequest_Applied{Applied: applied}})
	}, reconcilerConfig)

	buildOps := make(chan *agentv1.SyncResponse, a.cfg.BuildQueueSize)
	a.stats.queues.Store(&syncQueues{outbound: session.outbound, builds: buildOps})
	var workers sync.WaitGroup
	defer func() {
		cause := fmt.Errorf("sync stream completed: %w", context.Canceled)
		if result != nil {
			cause = fmt.Errorf("sync stream ended: %w: %w", result, context.Canceled)
		}
		endSession(cause)
		endStream(cause)
		workers.Wait()
		a.stats.connected.Store(0)
		a.stats.queues.Store(nil)
	}()

	workers.Go(func() {
		// Canceling the context alone leaves Receive waiting while the request side is idle.
		<-streamCtx.Done()
		closeStream(ctx, stream)
	})
	workers.Go(func() { rec.Run(sessionCtx) })
	workers.Go(func() { session.sendLoop(sessionCtx, endSession, endStream) })
	workers.Go(func() { a.reportState(sessionCtx, session) })
	workers.Go(func() { a.sendHeartbeats(sessionCtx, session.enqueue) })
	workers.Go(func() { a.runBuildOps(sessionCtx, buildOps, session) })
	prunes := make(chan *agentv1.Prune, 1)
	workers.Go(func() { a.runPrunes(sessionCtx, prunes) })
	resends := make(chan *agentv1.SendStatuses, 1)
	workers.Go(func() { a.resendStatuses(sessionCtx, resends) })

	silenceLimit := silentHeartbeats * a.heartbeatInterval
	silence := time.AfterFunc(silenceLimit, func() {
		err := errAPISilent
		if a.stats.connected.Load() == 0 {
			err = errAPIUnheard
		}
		endStream(fmt.Errorf("nothing received for %s: %w", silenceLimit, err))
	})
	for {
		// Only the wait for a message counts as silence, not the agent's own work between two messages.
		silence.Reset(silenceLimit)
		msg, err := stream.Receive()
		silence.Stop()
		if err != nil {
			// Receive reports only a cancellation for a stream the agent ended; the cause says why.
			if streamCtx.Err() != nil {
				return context.Cause(streamCtx)
			}
			return fmt.Errorf("receive sync message: %w", err)
		}
		switch m := msg.GetMessage().(type) {
		case *agentv1.SyncResponse_HeartbeatAck:
			// The API sends pending work unprompted; only this message shows that it receives what the agent sends.
			if a.stats.connected.Swap(1) == 0 {
				slog.InfoContext(ctx, "sync stream connected")
			}
		case *agentv1.SyncResponse_Prune:
			queueMerged(prunes, m.Prune)
		case *agentv1.SyncResponse_SendStatuses:
			queueMerged(resends, m.SendStatuses)
		case *agentv1.SyncResponse_JobRunAck:
			a.jobs.Acknowledge(m.JobRunAck)
		case *agentv1.SyncResponse_JobMissedAck:
			a.jobs.AcknowledgeMissed(m.JobMissedAck)
		case *agentv1.SyncResponse_StartBuild, *agentv1.SyncResponse_CancelBuild:
			select {
			case buildOps <- msg:
			case <-sessionCtx.Done():
			}
		default:
			submitPlacement(sessionCtx, rec, msg)
		}
	}
}

// queueMerged hands request to the worker that reads requests, adding what one the worker has not taken yet
// names. The receive loop is the only sender, so after the drain the send finds the slot empty.
func queueMerged[T proto.Message](requests chan T, request T) {
	select {
	case waiting := <-requests:
		proto.Merge(waiting, request)
		request = waiting
	default:
	}
	requests <- request
}

// resendStatuses sends the statuses the API asks for off the receive loop, which a full outbound buffer must
// not block.
func (a *Agent) resendStatuses(ctx context.Context, requests <-chan *agentv1.SendStatuses) {
	for {
		select {
		case <-ctx.Done():
			return
		case request := <-requests:
			a.watcher.Resend(request.GetPlacementIds())
		}
	}
}

// runPrunes applies Prune requests off the receive loop; a failed prune waits for the API to name
// the same objects again instead of ending the stream.
func (a *Agent) runPrunes(ctx context.Context, prunes <-chan *agentv1.Prune) {
	for {
		select {
		case <-ctx.Done():
			return
		case prune := <-prunes:
			err := a.applier.Prune(ctx, prune)
			if err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "failed to prune the cluster", "error", err)
			}
		}
	}
}

// sweepUnused deletes the staged env Secrets no Placement references and reports the environments
// without a Placement.
func (a *Agent) sweepUnused(ctx context.Context, session *syncSession) {
	if err := a.applier.PruneSecrets(ctx); err != nil && ctx.Err() == nil {
		slog.ErrorContext(ctx, "failed to prune staged env Secrets", "error", err)
	}
	empty, err := a.applier.EmptyEnvironments(ctx)
	if err != nil && ctx.Err() == nil {
		slog.ErrorContext(ctx, "failed to find the empty environments", "error", err)
	}
	for ids := range slices.Chunk(empty, emptyEnvironmentChunk) {
		session.enqueue(&agentv1.SyncRequest{Message: &agentv1.SyncRequest_EmptyEnvironments{
			EmptyEnvironments: &agentv1.EmptyEnvironments{EnvironmentIds: ids},
		}})
	}
}

// reportState forwards status changes, sends the inventory, whose fingerprints tell the API which statuses it
// lacks, and then replays the job runs and builds, while syncLoop receives pending work.
func (a *Agent) reportState(ctx context.Context, session *syncSession) {
	// Attached before the inventory, which then holds every status this misses.
	detach := a.watcher.Forward(func(status *agentv1.PlacementStatus) {
		session.enqueue(&agentv1.SyncRequest{Message: &agentv1.SyncRequest_Status{Status: status}})
	})
	defer detach()
	send := func(inventory *agentv1.Inventory) error {
		return sendInventoryChunks(inventory, func(request *agentv1.SyncRequest) error {
			session.enqueue(request)
			return ctx.Err()
		})
	}
	// Retries at the longest delay until the stream ends.
	retry := newReconnectBackoff(a.cfg).DelayFunc()
	err := retry.Until(ctx, true, true, func(ctx context.Context) (bool, error) {
		return a.sendInventory(ctx, session, send), nil
	})
	if err != nil {
		return
	}
	// Runs replay first, so a missed tick's blocking run is saved before the tick names it.
	detachRuns := a.jobs.Attach(func(report *agentv1.JobRunReport) {
		session.enqueue(&agentv1.SyncRequest{Message: &agentv1.SyncRequest_JobRun{JobRun: report}})
	})
	defer detachRuns()
	detachMissed := a.watcher.AttachMissed(func(report *agentv1.JobMissedReport) {
		session.enqueue(&agentv1.SyncRequest{Message: &agentv1.SyncRequest_JobMissed{JobMissed: report}})
	})
	defer detachMissed()
	detachBuilds := a.builds.Attach(func(status *agentv1.BuildStatus) {
		session.enqueue(buildStatusRequest(status))
	})
	defer detachBuilds()

	a.reportInventory(ctx, session, send)
}

// reportInventory sweeps what the cluster no longer uses at once and after each later inventory.
func (a *Agent) reportInventory(ctx context.Context, session *syncSession, send func(*agentv1.Inventory) error) {
	ticker := time.NewTicker(a.cfg.InventoryInterval)
	defer ticker.Stop()
	for {
		a.sweepUnused(ctx, session)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.sendInventory(ctx, session, send)
		}
	}
}

// sendInventory reports whether it sent the inventory. It logs and counts a failure.
func (a *Agent) sendInventory(ctx context.Context, session *syncSession, send func(*agentv1.Inventory) error) bool {
	sequence := session.buildStartSequence.Load()
	err := a.builds.WithInventory(ctx, func(builds []*agentv1.InventoryBuild) error {
		return a.watcher.WithInventory(ctx, func(inventory *agentv1.Inventory) error {
			inventory.BuildStartSequence = sequence
			inventory.Builds = builds
			held := a.jobs.HeldDeployments()
			for _, entry := range inventory.GetEntries() {
				entry.JobDeploymentIds = held[entry.GetPlacementId()]
			}
			return send(inventory)
		})
	})
	if err != nil && ctx.Err() == nil {
		a.stats.inventoryFailures.Add(1)
		slog.ErrorContext(ctx, "failed to send inventory", "error", err)
	}
	return err == nil
}

func buildStatusRequest(status *agentv1.BuildStatus) *agentv1.SyncRequest {
	return &agentv1.SyncRequest{Message: &agentv1.SyncRequest_BuildStatus{BuildStatus: status}}
}

func (a *Agent) runBuildOps(
	ctx context.Context,
	ops <-chan *agentv1.SyncResponse,
	session *syncSession,
) {
	report := func(status *agentv1.BuildStatus) {
		request := buildStatusRequest(status)
		session.enqueue(request)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case msg := <-ops:
			a.builds.Handle(ctx, msg, report)
			if start := msg.GetStartBuild(); start != nil {
				session.buildStartSequence.Store(start.GetSequence())
			}
		}
	}
}

func inventoryRequest(inventory *agentv1.Inventory) *agentv1.SyncRequest {
	return &agentv1.SyncRequest{Message: &agentv1.SyncRequest_InventoryChunk{InventoryChunk: inventory}}
}

func submitPlacement(ctx context.Context, rec *reconciler.Reconciler, msg *agentv1.SyncResponse) {
	switch m := msg.GetMessage().(type) {
	case *agentv1.SyncResponse_Apply:
		slog.InfoContext(ctx, "received placement",
			"placement_id", m.Apply.GetPlacementId(),
			"revision", m.Apply.GetRevision(),
			"resource_id", m.Apply.GetResourceId(),
		)
		rec.Submit(reconciler.Work{Placement: applier.Placement{
			ID:          m.Apply.GetPlacementId(),
			Revision:    m.Apply.GetRevision(),
			ResourceID:  m.Apply.GetResourceId(),
			Application: m.Apply.GetApplication(),
			EnvSecret:   envSecretOf(m.Apply.GetEnvSecret()),
			Traceparent: m.Apply.GetTraceparent(),
		}})
	case *agentv1.SyncResponse_Delete:
		slog.InfoContext(ctx, "received placement deletion",
			"placement_id", m.Delete.GetPlacementId(),
			"revision", m.Delete.GetRevision(),
			"resource_id", m.Delete.GetResourceId(),
		)
		rec.Submit(reconciler.Work{
			Placement: applier.Placement{
				ID:            m.Delete.GetPlacementId(),
				EnvironmentID: m.Delete.GetEnvironmentId(),
				Revision:      m.Delete.GetRevision(),
				ResourceID:    m.Delete.GetResourceId(),
			},
			Delete: true,
		})
	default:
		slog.WarnContext(ctx, "ignoring empty sync message")
	}
}

func envSecretOf(secret *agentv1.EnvSecret) *applier.EnvSecret {
	if secret == nil {
		return nil
	}
	return &applier.EnvSecret{Revision: secret.GetRevision(), Data: secret.GetData()}
}

func closeStream(ctx context.Context, stream agentv1connect.AgentServiceSyncClientStream) {
	if err := stream.Close(); err != nil {
		slog.DebugContext(ctx, "close sync stream response", "error", err)
	}
}
