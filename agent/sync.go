package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/team-loco/loco/agent/pkg/applier"
	"github.com/team-loco/loco/agent/pkg/reconciler"
	"github.com/team-loco/loco/agent/pkg/rpcretry"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	"github.com/team-loco/loco/gen/go/loco/agent/v1/agentv1connect"
)

// unansweredHeartbeats is how many heartbeat intervals the API may leave a stream unanswered before the agent warns.
// The API answers every inventory with KeepWorkspaces, so a working stream gets one within seconds.
const unansweredHeartbeats = 2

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

func (ss *syncSession) sendLoop(ctx context.Context, sendErr chan<- error) {
	for {
		select {
		case <-ctx.Done():
			return
		case msg := <-ss.outbound:
			if err := ss.stream.Send(msg); err != nil {
				// Receive owns the response body and returns the server's final status after Send gets EOF.
				if !errors.Is(err, io.EOF) {
					select {
					case sendErr <- err:
					case <-ctx.Done():
					}
				}
				return
			}
		}
	}
}

func (a *Agent) syncLoop(ctx context.Context) (result error) {
	streamCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(fmt.Errorf("sync stream completed: %w", context.Canceled))

	stream, err := a.client.Sync(streamCtx)
	if err != nil {
		cancel(fmt.Errorf("opening sync stream failed: %w: %w", err, context.Canceled))
		return err
	}

	session := &syncSession{
		stream:   stream,
		outbound: make(chan *agentv1.SyncRequest, a.cfg.SyncOutboundBuffer),
		done:     streamCtx.Done(),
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
		cancel(cause)
		closeStream(ctx, stream)
		workers.Wait()
		a.stats.connected.Store(0)
		a.stats.queues.Store(nil)
	}()

	sendErr := make(chan error, 1)
	workers.Go(func() { rec.Run(streamCtx) })
	workers.Go(func() { session.sendLoop(streamCtx, sendErr) })
	workers.Go(func() {
		err := a.reportState(streamCtx, session)
		select {
		case sendErr <- err:
		case <-streamCtx.Done():
		}
	})
	workers.Go(func() { a.sendHeartbeats(streamCtx, session.enqueue) })
	workers.Go(func() { a.runBuildOps(streamCtx, buildOps, session) })
	prunes := make(chan *agentv1.KeepWorkspaces, 1)
	workers.Go(func() { a.runPrunes(streamCtx, prunes) })
	received := make(chan *agentv1.SyncResponse)
	recvErr := make(chan error, 1)
	workers.Go(func() { receiveSync(streamCtx, stream, received, recvErr) })

	unanswered := time.NewTimer(unansweredHeartbeats * a.heartbeatInterval)
	defer unanswered.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-unanswered.C:
			slog.WarnContext(ctx, "the API has not answered the inventory on the sync stream; "+
				"a proxy or tunnel between the agent and the API may not carry two-way HTTP/2 streams",
				"control_plane_url", a.cfg.ControlPlaneURL)
		case err := <-sendErr:
			return fmt.Errorf("send sync message: %w", err)
		case err := <-recvErr:
			return fmt.Errorf("receive sync message: %w", err)
		case msg := <-received:
			if keep := msg.GetKeepWorkspaces(); keep != nil {
				// The API sends pending work unprompted; only this message shows that it receives what the agent sends.
				if a.stats.connected.Swap(1) == 0 {
					unanswered.Stop()
					slog.InfoContext(ctx, "sync stream connected")
				}
				queuePrune(prunes, keep)
				continue
			}
			if ack := msg.GetJobRunAck(); ack != nil {
				a.jobs.Acknowledge(ack)
				continue
			}
			if ack := msg.GetJobMissedAck(); ack != nil {
				a.jobs.AcknowledgeMissed(ack)
				continue
			}
			if isBuildMessage(msg) {
				select {
				case buildOps <- msg:
				case <-streamCtx.Done():
					return streamCtx.Err()
				}
				continue
			}
			submitPlacement(streamCtx, rec, msg)
		}
	}
}

// queuePrune hands keep to the prune worker, adding the placements of a request the worker has not
// taken yet. The receive loop is the only sender, so after the drain the send finds the slot empty.
func queuePrune(prunes chan *agentv1.KeepWorkspaces, keep *agentv1.KeepWorkspaces) {
	select {
	case waiting := <-prunes:
		keep.OrphanPlacementIds = append(waiting.GetOrphanPlacementIds(), keep.GetOrphanPlacementIds()...)
		keep.FailedDeletePlacementIds = append(
			waiting.GetFailedDeletePlacementIds(), keep.GetFailedDeletePlacementIds()...,
		)
	default:
	}
	prunes <- keep
}

// runPrunes applies KeepWorkspaces requests off the receive loop; a failed prune waits for the
// next inventory's request instead of ending the stream.
func (a *Agent) runPrunes(ctx context.Context, prunes <-chan *agentv1.KeepWorkspaces) {
	for {
		select {
		case <-ctx.Done():
			return
		case keep := <-prunes:
			err := a.applier.KeepWorkspaces(ctx, keep)
			if err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "failed to prune workspaces", "error", err)
			}
		}
	}
}

func receiveSync(
	ctx context.Context,
	stream agentv1connect.AgentServiceSyncClientStream,
	received chan<- *agentv1.SyncResponse,
	recvErr chan<- error,
) {
	for {
		msg, err := stream.Receive()
		if err != nil {
			recvErr <- err
			return
		}
		select {
		case received <- msg:
		case <-ctx.Done():
			return
		}
	}
}

// reportState sends inventory before replaying statuses, while syncLoop receives pending work.
func (a *Agent) reportState(ctx context.Context, session *syncSession) error {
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
		return err
	}
	detach := a.watcher.Attach(func(status *agentv1.PlacementStatus) {
		session.enqueue(&agentv1.SyncRequest{Message: &agentv1.SyncRequest_Status{Status: status}})
	})
	defer detach()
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
	return ctx.Err()
}

func (a *Agent) reportInventory(ctx context.Context, session *syncSession, send func(*agentv1.Inventory) error) {
	ticker := time.NewTicker(a.cfg.InventoryInterval)
	defer ticker.Stop()
	for {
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

func isBuildMessage(msg *agentv1.SyncResponse) bool {
	switch msg.GetMessage().(type) {
	case *agentv1.SyncResponse_StartBuild:
		return true
	case *agentv1.SyncResponse_CancelBuild:
		return true
	default:
		return false
	}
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
