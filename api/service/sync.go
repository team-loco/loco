package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/reflect/protoreflect"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	"github.com/team-loco/loco/gen/go/loco/agent/v1/agentv1connect"
	"github.com/team-loco/loco/internal/rpcerr"
	"github.com/team-loco/loco/internal/tracespan"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var errSyncSuperseded = errors.New("a newer sync stream for this cluster is connected")

// errUnsavableReport marks an agent report that names something its cluster does not have.
var errUnsavableReport = errors.New("the report cannot be saved")

// syncReportQueue is how many agent reports one sync stream queues; a full queue pauses reading the stream.
const syncReportQueue = 1024

// heartbeatAckInterval is the shortest time between two HeartbeatAcks on one stream.
const heartbeatAckInterval = time.Second

type syncStream = agentv1connect.AgentServiceSyncServerStream

func (s *AgentServer) Sync(ctx context.Context, stream syncStream) (result error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	cluster, err := s.clusters.Authenticate(ctx, info.RequestHeader().Get("Authorization"))
	if err != nil {
		return agentAuthError(err)
	}

	listener := s.notifier.Listen(cluster.ID)
	defer listener.Close()

	generation, err := s.queries.BeginClusterSync(ctx, cluster.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return rpcerr.New(connect.CodePermissionDenied, ErrClusterRemoved)
	}
	if err != nil {
		slog.ErrorContext(ctx, "failed to begin cluster sync", "cluster_id", cluster.ID, "error", err)
		return connect.NewError(connect.CodeUnavailable, publicRequestFailed).WithCause(err)
	}
	clusterIDText := cluster.ID.String()
	if notifyErr := s.queries.NotifyClusterPlacements(ctx, clusterIDText); notifyErr != nil {
		slog.WarnContext(ctx, "failed to announce sync stream", "cluster_id", cluster.ID, "error", notifyErr)
	}

	slog.InfoContext(ctx, "sync stream opened", "cluster_id", cluster.ID, "generation", generation)

	recvCtx, cancel := context.WithCancelCause(ctx)
	defer func() {
		cause := fmt.Errorf("agent sync stream completed: %w", context.Canceled)
		if result != nil {
			cause = fmt.Errorf("agent sync stream ended: %w: %w", result, context.Canceled)
		}
		cancel(cause)
	}()
	send := func(msg *agentv1.SyncResponse) error {
		_, span := s.responseSpan(ctx, cluster.ID, msg)
		err := stream.Send(msg)
		tracespan.End(span, err)
		return err
	}
	session := newSyncSession(s, cluster.ID, send)
	session.generation = generation
	recvErr := make(chan error, 1)
	go session.receiveReports(recvCtx, stream, recvErr)
	// A stream that ends drops its queued reports; the agent's next stream replays its statuses and inventory.
	reportCtx, dropReports := context.WithCancelCause(recvCtx)
	var reports sync.WaitGroup
	defer reports.Wait()
	defer func() {
		cause := fmt.Errorf("agent sync stream completed; queued reports discarded: %w", context.Canceled)
		if result != nil {
			cause = fmt.Errorf("agent sync stream ended; queued reports discarded: %w: %w", result, context.Canceled)
		}
		dropReports(cause)
	}()
	reports.Go(func() { session.applyReports(reportCtx) })

	poll := time.NewTicker(s.notifier.PollInterval())
	defer poll.Stop()
	dirty := true
	var retryDue <-chan time.Time
	// A newer stream announces itself on the listener; the poll covers a lost notification.
	for {
		if dirty {
			if sendErr := session.sendPending(ctx); sendErr != nil {
				return sendErr
			}
			dirty = false
			session.retryRecorded = true
		}
		if session.retryRecorded {
			session.retryRecorded = false
			retryDue = nil
			if wait, scheduled := session.nextRetry(ctx); scheduled {
				retryDue = time.After(wait)
			}
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-recvErr:
			slog.InfoContext(ctx, "sync stream closed", "cluster_id", cluster.ID, "error", err)
			return err
		case <-listener.Wake():
			if err := s.checkSyncGeneration(ctx, cluster.ID, generation); err != nil {
				return err
			}
			dirty = true
		case <-poll.C:
			if err := s.checkSyncGeneration(ctx, cluster.ID, generation); err != nil {
				return err
			}
			dirty = true
		case <-retryDue:
			dirty = true
		case <-session.handled:
			if err := session.acknowledgeHandled(); err != nil {
				return err
			}
		case <-session.settledReady:
			if err := session.settle(ctx); err != nil {
				return err
			}
		}
	}
}

func (s *AgentServer) checkSyncGeneration(ctx context.Context, clusterID uuid.UUID, generation int64) error {
	current, err := s.queries.GetClusterSyncGeneration(ctx, clusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return rpcerr.New(connect.CodePermissionDenied, ErrClusterRemoved)
	}
	if err != nil {
		return connect.NewError(connect.CodeUnavailable, publicRequestFailed).WithCause(err)
	}
	if current != generation {
		return rpcerr.New(connect.CodeAborted, errSyncSuperseded)
	}
	return nil
}

// lockSyncGeneration holds the cluster's sync generation until the transaction ends, so a newer
// stream cannot take over while a report of this stream writes.
func lockSyncGeneration(ctx context.Context, qtx *genDb.Queries, clusterID uuid.UUID, generation int64) error {
	current, err := qtx.LockClusterSyncGeneration(ctx, clusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return rpcerr.New(connect.CodePermissionDenied, ErrClusterRemoved)
	}
	if err != nil {
		return fmt.Errorf("lock sync generation: %w", err)
	}
	if current != generation {
		return rpcerr.New(connect.CodeAborted, errSyncSuperseded)
	}
	return nil
}

// receiveReports admits reports independently of response writes, so bounded queues in both
// peers cannot stop each other from draining the stream.
func (ss *syncSession) receiveReports(
	ctx context.Context,
	stream syncStream,
	recvErr chan<- error,
) {
	for {
		msg, err := stream.Receive()
		if err != nil {
			if errors.Is(err, io.EOF) {
				recvErr <- nil
			} else {
				recvErr <- err
			}
			return
		}
		if err := ss.handle(ctx, msg); err != nil {
			recvErr <- err
			return
		}
	}
}

type syncSession struct {
	generation    int64
	server        *AgentServer
	clusterID     uuid.UUID
	sendFn        func(*agentv1.SyncResponse) error
	sent          map[uuid.UUID]int64
	builds        buildTracker
	retryRecorded bool
	// reports queues the agent reports that write the database, for one worker to apply in order.
	reports chan func(context.Context)
	// settled holds what applied reports change in the session, for the main sync loop to run in order.
	settledMu    sync.Mutex
	settled      []settleFunc
	settledReady chan struct{}
	// finishing holds the builds whose finish is recorded but not yet settled, guarded by settledMu.
	finishing map[uuid.UUID]struct{}
	// capabilities holds the newest heartbeat not yet stored. Only the report receiver sends.
	capabilities chan *agentv1.Heartbeat
	// inventory is owned by the report worker and discarded when this stream ends.
	inventory *agentv1.Inventory
	// unsaved holds the newest report about each subject that the API failed to save, by reportSubject.
	// The report worker owns it.
	unsaved map[string]*agentv1.SyncRequest
	// handled signals the main sync loop that a message from the agent was handled.
	handled chan struct{}
	// acknowledged is when the main sync loop last sent a HeartbeatAck.
	acknowledged time.Time
}

// settleFunc runs on the main sync loop, which owns the session's state and the stream's sends.
type settleFunc func(context.Context) error

func newSyncSession(
	server *AgentServer,
	clusterID uuid.UUID,
	sendFn func(*agentv1.SyncResponse) error,
) *syncSession {
	return &syncSession{
		server:       server,
		clusterID:    clusterID,
		sendFn:       sendFn,
		sent:         make(map[uuid.UUID]int64),
		builds:       newBuildTracker(),
		reports:      make(chan func(context.Context), syncReportQueue),
		settledReady: make(chan struct{}, 1),
		capabilities: make(chan *agentv1.Heartbeat, 1),
		finishing:    make(map[uuid.UUID]struct{}),
		unsaved:      make(map[string]*agentv1.SyncRequest),
		handled:      make(chan struct{}, 1),
	}
}

// markHandled records progress on what the agent sent. Work the API started does not count: it goes on
// while nothing from the agent arrives.
func (ss *syncSession) markHandled() {
	select {
	case ss.handled <- struct{}{}:
	default:
	}
}

// acknowledgeHandled tells the agent that the API handles its messages. Only the main sync loop calls it.
func (ss *syncSession) acknowledgeHandled() error {
	if time.Since(ss.acknowledged) < heartbeatAckInterval {
		return nil
	}
	ss.acknowledged = time.Now()
	ack := &agentv1.SyncResponse{Message: &agentv1.SyncResponse_HeartbeatAck{HeartbeatAck: &agentv1.HeartbeatAck{}}}
	if err := ss.sendFn(ack); err != nil {
		return fmt.Errorf("send heartbeat ack: %w", err)
	}
	return nil
}

// applyReports applies queued reports and the newest capabilities one at a time until ctx ends.
func (ss *syncSession) applyReports(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case apply := <-ss.reports:
			if ctx.Err() != nil {
				return
			}
			apply(ctx)
		case heartbeat := <-ss.capabilities:
			ss.applyHeartbeat(ctx, heartbeat)
		}
	}
}

// applyHeartbeat stores the heartbeat's capabilities, then tries the reports the API failed to save again.
func (ss *syncSession) applyHeartbeat(ctx context.Context, heartbeat *agentv1.Heartbeat) {
	ss.server.recordClusterReport(ctx, ss.clusterID, ss.generation, heartbeat)
	ss.markHandled()
	// The map's random order gives every report its turn when new reports cut a pass short.
	for _, msg := range slices.Collect(maps.Values(ss.unsaved)) {
		ss.applyReport(ctx, func(ctx context.Context) (settleFunc, error) { return ss.save(ctx, msg) })
		ss.markHandled()
		if len(ss.reports) > 0 || ctx.Err() != nil {
			return
		}
	}
}

// queueReport queues a report for the worker. A superseded stream ends when it sees the newer
// generation, which drops the reports still queued; each report's writes lock the generation, so
// one that runs before then records nothing.
func (ss *syncSession) queueReport(
	ctx context.Context,
	apply func(context.Context) (settleFunc, error),
) error {
	select {
	case ss.reports <- func(ctx context.Context) { ss.applyReport(ctx, apply) }:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// applyReport runs apply and queues what it settles. An error ends the stream.
func (ss *syncSession) applyReport(ctx context.Context, apply func(context.Context) (settleFunc, error)) {
	settle, err := apply(ctx)
	if err != nil {
		settle = func(context.Context) error { return err }
	}
	ss.addSettled(settle)
}

// endsStream reports whether a failed write leaves the stream no use: a newer stream took over, the cluster
// was removed, or the stream is ending.
func endsStream(ctx context.Context, err error) bool {
	return errors.Is(err, errSyncSuperseded) || errors.Is(err, ErrClusterRemoved) || ctx.Err() != nil
}

func (ss *syncSession) addSettled(settle settleFunc) {
	if settle == nil {
		return
	}
	ss.settledMu.Lock()
	ss.settled = append(ss.settled, settle)
	ss.settledMu.Unlock()
	select {
	case ss.settledReady <- struct{}{}:
	default:
	}
}

// settle runs what the applied reports change in the session, in the order they were applied.
func (ss *syncSession) settle(ctx context.Context) error {
	ss.settledMu.Lock()
	settled := ss.settled
	ss.settled = nil
	ss.settledMu.Unlock()
	for _, settle := range settled {
		if err := settle(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (ss *syncSession) nextRetry(ctx context.Context) (time.Duration, bool) {
	waitMs, err := ss.server.queries.NextPlacementRetry(ctx, ss.clusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		slog.ErrorContext(ctx, "failed to read the next placement retry", "cluster_id", ss.clusterID, "error", err)
		return 0, false
	}
	return time.Duration(waitMs) * time.Millisecond, true
}

func (ss *syncSession) sendPending(ctx context.Context) error {
	if err := ss.sendPendingPlacements(ctx); err != nil {
		return err
	}
	return ss.reconcileBuilds(ctx)
}

func (ss *syncSession) sendPendingPlacements(ctx context.Context) error {
	listed, err := ss.server.queries.ListPendingPlacements(ctx, ss.clusterID)
	if err != nil {
		return fmt.Errorf("list pending placements: %w", err)
	}
	ids := make([]uuid.UUID, 0, len(listed))
	for _, placement := range listed {
		if ss.sent[placement.ID] != placement.DesiredRevision {
			ids = append(ids, placement.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return ss.sendPlacements(ctx, ids)
}

func (ss *syncSession) sendPlacements(ctx context.Context, ids []uuid.UUID) error {
	placements, secrets, err := ss.server.readPlacements(ctx, func(
		ctx context.Context,
		q *genDb.Queries,
	) ([]syncPlacement, error) {
		return listSyncPlacements(ctx, q, ss.clusterID, ids)
	})
	if err != nil {
		return fmt.Errorf("read placements: %w", err)
	}
	defer secrets.zero()
	for _, placement := range placements {
		if sendErr := ss.send(ctx, secrets, placement); sendErr != nil {
			return sendErr
		}
		// Placements whose secrets cannot be read send nothing, and each can wait for the key provider's timeout.
		select {
		case <-ss.handled:
			if ackErr := ss.acknowledgeHandled(); ackErr != nil {
				return ackErr
			}
		default:
		}
	}
	return nil
}

func listSyncPlacements(
	ctx context.Context,
	q *genDb.Queries,
	clusterID uuid.UUID,
	ids []uuid.UUID,
) ([]syncPlacement, error) {
	rows, err := q.ListPlacementsByIDs(ctx, genDb.ListPlacementsByIDsParams{ClusterID: clusterID, Ids: ids})
	if err != nil {
		return nil, err
	}
	placements := make([]syncPlacement, 0, len(rows))
	for _, row := range rows {
		placement := row.Placement
		if changesOnDelivery(row) {
			placement, err = deliveredPlacement(placement, row.Suspended, row.VolumeReported)
			if err != nil {
				slog.ErrorContext(ctx, "placement not sent", "placement_id", placement.ID, "error", err)
				continue
			}
		}
		placements = append(placements, syncPlacement{Placement: placement, traceparent: row.Traceparent})
	}
	return placements, nil
}

// changesOnDelivery reports whether a cluster gets the placement with more than its stored spec.
func changesOnDelivery(row genDb.ListPlacementsByIDsRow) bool {
	if row.Placement.DesiredDeleted {
		return false
	}
	limited := row.Suspended || row.OrgStorageFull
	reported := row.Placement.VolumeDiskSince != nil || row.VolumeReported
	return limited || reported || pendingBackupRequest(row.Placement.VolumeBackupRequestedAt) != nil
}

// deliveredPlacement is the placement a cluster gets while its organization is suspended or over its bucket
// storage limit, or for a volume that had a disk or waits for a requested backup. It is made on delivery, so a
// placement written before or after any of these began carries it.
func deliveredPlacement(placement genDb.Placement, suspended, volumeReported bool) (genDb.Placement, error) {
	payload, err := decodePlacement(placement)
	if err != nil {
		return placement, err
	}
	if suspended && !payload.AppSpec.HoldsData() {
		placement.DesiredDeleted = true
		placement.DesiredSpec = nil
		return placement, nil
	}
	if bucket := payload.AppSpec.BucketSpec; bucket != nil {
		bucket.WritesPaused = true
		if suspended {
			bucket.ExpiryRules = nil
		}
	}
	if volume := payload.AppSpec.VolumeSpec; volume != nil {
		if requestedAt := pendingBackupRequest(placement.VolumeBackupRequestedAt); requestedAt != nil {
			volume.BackupRequestedAt = new(metav1.NewMicroTime(*requestedAt))
		}
		// A region reports backups for a volume without a disk too, but for a restored one only once its files are there.
		restored := volume.RestoreFrom != nil && volumeReported
		if volume.HadDisk = placement.VolumeDiskSince != nil || restored; volume.HadDisk {
			volume.RestoreFrom = nil
		}
	}
	placement.DesiredSpec, err = json.Marshal(payload)
	if err != nil {
		return placement, fmt.Errorf("encode placement %s: %w", placement.ID, err)
	}
	return placement, nil
}

func (ss *syncSession) send(ctx context.Context, secrets *secretSnapshot, listed syncPlacement) error {
	placement := listed.Placement
	var envSecret *agentv1.EnvSecret
	if !placement.DesiredDeleted && len(placement.SecretEnv) > 0 {
		secret, err := secrets.envSecret(ctx, placement)
		if isPlacementSecretError(err) {
			return ss.reject(ctx, placement, err)
		}
		if err != nil {
			slog.ErrorContext(ctx, "failed to load the secrets of a placement",
				"cluster_id", ss.clusterID,
				"placement_id", placement.ID,
				"revision", placement.DesiredRevision,
				"error", err,
			)
			return nil
		}
		envSecret = secret
		defer zeroEnvSecretData(envSecret.GetData())
	}
	msg := placementMessage(placement, envSecret, listed.traceparent)
	if err := ss.sendFn(msg); err != nil {
		return fmt.Errorf("send placement %s: %w", placement.ID, err)
	}
	ss.sent[placement.ID] = placement.DesiredRevision
	return nil
}

// reject queues the error as the placement's apply error and counts the placement sent until it settles. An
// error the API fails to save leaves the placement unsent, for the next poll to reject again.
func (ss *syncSession) reject(ctx context.Context, placement genDb.Placement, err error) error {
	ss.sent[placement.ID] = placement.DesiredRevision
	applied := &agentv1.Applied{
		PlacementId: placement.ID.String(),
		Revision:    placement.DesiredRevision,
		Error:       err.Error(),
	}
	return ss.queueReport(ctx, func(ctx context.Context) (settleFunc, error) {
		err := ss.server.recordApplyError(ctx, ss.clusterID, ss.generation, placement.ID, applied)
		if err != nil && endsStream(ctx, err) {
			return nil, err
		}
		if err != nil {
			slog.ErrorContext(ctx, "failed to save why a placement was not sent",
				"cluster_id", ss.clusterID, "error", err)
		}
		return ss.retryUnsent(placement.ID, placement.DesiredRevision), nil
	})
}

// retryAfterFailedApply leaves a placement unsent once the agent stops retrying its apply.
func (ss *syncSession) retryAfterFailedApply(applied *agentv1.Applied) settleFunc {
	placementID, err := uuid.Parse(applied.GetPlacementId())
	if err != nil || applied.GetError() == "" || applied.GetRetrying() {
		return nil
	}
	return ss.retryUnsent(placementID, applied.GetRevision())
}

// retryUnsent leaves the placement's revision unsent and reschedules the next retry.
func (ss *syncSession) retryUnsent(placementID uuid.UUID, revision int64) settleFunc {
	return func(context.Context) error {
		if ss.sent[placementID] == revision {
			delete(ss.sent, placementID)
		}
		ss.retryRecorded = true
		return nil
	}
}

func placementMessage(
	placement genDb.Placement,
	envSecret *agentv1.EnvSecret,
	traceparent string,
) *agentv1.SyncResponse {
	resourceID := placement.ResourceID.String()
	placementID := placement.ID.String()
	if placement.DesiredDeleted {
		return &agentv1.SyncResponse{
			Message: &agentv1.SyncResponse_Delete{
				Delete: &agentv1.Delete{
					EnvironmentId: placement.EnvironmentID.String(),
					PlacementId:   placementID,
					Revision:      placement.DesiredRevision,
					ResourceId:    resourceID,
				},
			},
		}
	}
	return &agentv1.SyncResponse{
		Message: &agentv1.SyncResponse_Apply{
			Apply: &agentv1.Apply{
				PlacementId: placementID,
				Revision:    placement.DesiredRevision,
				ResourceId:  resourceID,
				Application: placement.DesiredSpec,
				EnvSecret:   envSecret,
				Traceparent: traceparent,
			},
		},
	}
}

// removeNULs removes the NUL characters from the message's strings: PostgreSQL text cannot hold them.
func removeNULs(msg protoreflect.Message) {
	clean := func(v protoreflect.Value) protoreflect.Value {
		return protoreflect.ValueOfString(strings.ReplaceAll(v.String(), "\x00", ""))
	}
	msg.Range(func(field protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case field.Message() != nil && field.IsList():
			for i := range v.List().Len() {
				removeNULs(v.List().Get(i).Message())
			}
		case field.Message() != nil:
			removeNULs(v.Message())
		case field.Kind() == protoreflect.StringKind && field.IsList():
			for i := range v.List().Len() {
				v.List().Set(i, clean(v.List().Get(i)))
			}
		case field.Kind() == protoreflect.StringKind:
			msg.Set(field, clean(v))
		}
		return true
	})
}

// handle records a heartbeat at once and queues every other report.
func (ss *syncSession) handle(ctx context.Context, msg *agentv1.SyncRequest) error {
	removeNULs(msg.ProtoReflect())
	if heartbeat := msg.GetHeartbeat(); heartbeat != nil {
		ss.recordHeartbeat(ctx, heartbeat)
		return nil
	}
	return ss.queueReport(ctx, func(ctx context.Context) (settleFunc, error) {
		defer ss.markHandled()
		return ss.save(ctx, msg)
	})
}

// save applies a report. One about a single subject that the API fails to save is tried again after each
// heartbeat until it is saved or a newer one about that subject arrives. An unsavable report is dropped. An
// inventory or a list of empty environments the API fails to handle ends the stream, and the agent sends a new one
// on its next stream.
func (ss *syncSession) save(ctx context.Context, msg *agentv1.SyncRequest) (settleFunc, error) {
	subject := reportSubject(msg)
	delete(ss.unsaved, subject)
	ctx, span := ss.server.requestSpan(ctx, ss.clusterID, msg)
	settle, err := ss.apply(ctx, msg)
	tracespan.End(span, err)
	if err == nil {
		return settle, nil
	}
	if subject == "" || endsStream(ctx, err) {
		return nil, err
	}
	if errors.Is(err, errUnsavableReport) {
		slog.ErrorContext(ctx, "dropping an agent report that cannot be saved",
			"cluster_id", ss.clusterID, "error", err)
		return nil, nil
	}
	slog.ErrorContext(ctx, "failed to save an agent report", "cluster_id", ss.clusterID, "error", err)
	ss.unsaved[subject] = msg
	return nil, nil
}

// reportSubject names the placement, build or job run a report is about. An inventory and a
// list of empty environments are about the whole cluster and have none.
func reportSubject(msg *agentv1.SyncRequest) string {
	switch m := msg.GetMessage().(type) {
	case *agentv1.SyncRequest_Status:
		return "status/" + m.Status.GetPlacementId()
	case *agentv1.SyncRequest_Applied:
		return "applied/" + m.Applied.GetPlacementId()
	case *agentv1.SyncRequest_BuildStatus:
		return "build/" + m.BuildStatus.GetBuildId()
	case *agentv1.SyncRequest_JobRun:
		return "job run/" + m.JobRun.GetJobUid()
	case *agentv1.SyncRequest_JobMissed:
		return "job missed/" + m.JobMissed.GetPlacementId()
	default:
		return ""
	}
}

// recordHeartbeat records a valid heartbeat's liveness and hands its capabilities to the worker without waiting.
// Capabilities are a snapshot: a newer heartbeat replaces one the worker has not stored yet.
func (ss *syncSession) recordHeartbeat(ctx context.Context, heartbeat *agentv1.Heartbeat) {
	// The sync stream bypasses the validation interceptor, and an unknown role cannot be stored.
	if err := protovalidate.Validate(heartbeat); err != nil {
		slog.WarnContext(ctx, "ignoring an invalid heartbeat", "error", err, "cluster_id", ss.clusterID)
		return
	}
	ss.server.recordHeartbeat(ctx, ss.clusterID, ss.generation, heartbeat)
	// The receive loop is the only sender, so after the drain the send finds the slot empty.
	select {
	case <-ss.capabilities:
	default:
	}
	ss.capabilities <- heartbeat
}

// apply records a report and returns what it changes in the session.
func (ss *syncSession) apply(ctx context.Context, msg *agentv1.SyncRequest) (settleFunc, error) {
	switch m := msg.GetMessage().(type) {
	case *agentv1.SyncRequest_Status:
		return nil, ss.server.saveStatus(ctx, ss.clusterID, ss.generation, m.Status)
	case *agentv1.SyncRequest_InventoryChunk:
		return ss.applyInventoryChunk(ctx, m.InventoryChunk)
	case *agentv1.SyncRequest_Applied:
		if err := ss.server.saveApplied(ctx, ss.clusterID, ss.generation, m.Applied); err != nil {
			return nil, err
		}
		return ss.retryAfterFailedApply(m.Applied), nil
	case *agentv1.SyncRequest_BuildStatus:
		return ss.applyBuildStatus(ctx, m.BuildStatus)
	case *agentv1.SyncRequest_JobRun:
		return ss.applyJobRun(ctx, m.JobRun)
	case *agentv1.SyncRequest_JobMissed:
		return ss.applyJobMissed(ctx, m.JobMissed)
	case *agentv1.SyncRequest_EmptyEnvironments:
		return func(ctx context.Context) error { return ss.pruneEnvironments(ctx, m.EmptyEnvironments) }, nil
	default:
		slog.WarnContext(ctx, "ignoring empty sync message", "cluster_id", ss.clusterID)
		return nil, nil
	}
}

type placementRevision struct {
	id               uuid.UUID
	desiredRevision  int64
	desiredDeleted   bool
	suspended        bool
	appliedRevision  int64
	observedRevision int64
	observed         bool
	envSecretPending bool
}

type inventoryAction int

const (
	inventoryInSync inventoryAction = iota
	inventorySend
	inventoryMarkApplied
	inventoryAhead
)

func diffInventory(rev placementRevision) inventoryAction {
	if rev.observed && rev.observedRevision > rev.desiredRevision {
		return inventoryAhead
	}
	if rev.desiredDeleted {
		return inventorySend
	}
	if rev.suspended && !rev.observed && rev.appliedRevision >= rev.desiredRevision {
		return inventoryInSync
	}
	if !rev.observed || rev.observedRevision < rev.desiredRevision {
		return inventorySend
	}
	if rev.envSecretPending {
		return inventorySend
	}
	if rev.appliedRevision < rev.desiredRevision {
		return inventoryMarkApplied
	}
	return inventoryInSync
}

// applyInventoryChunk waits for a complete snapshot before treating an absent placement or build as missing.
func (ss *syncSession) applyInventoryChunk(ctx context.Context, chunk *agentv1.Inventory) (settleFunc, error) {
	if ss.inventory == nil {
		ss.inventory = &agentv1.Inventory{BuildStartSequence: chunk.GetBuildStartSequence()}
	}
	ss.inventory.Entries = append(ss.inventory.Entries, chunk.GetEntries()...)
	ss.inventory.Builds = append(ss.inventory.Builds, chunk.GetBuilds()...)
	if !chunk.GetComplete() {
		return nil, nil
	}
	inventory := ss.inventory
	ss.inventory = nil
	return ss.applyInventory(ctx, inventory)
}

// applyInventory records what the cluster holds; its settleFunc resends what it lacks and reconciles its builds.
func (ss *syncSession) applyInventory(ctx context.Context, inventory *agentv1.Inventory) (settleFunc, error) {
	placements, err := ss.recordPlacementInventory(ctx, inventory)
	if err != nil {
		return nil, err
	}
	builds := readBuildInventory(ctx, ss.clusterID, inventory.GetBuilds())
	if err := ss.server.failClusterBuilds(ctx, ss.generation, genDb.FailClusterBuildsParams{
		ClusterID:      &ss.clusterID,
		PreviousStatus: genDb.BuildStatusRunning,
		Held:           builds.held,
		Message:        buildMissingMessage,
	}); err != nil {
		return nil, err
	}
	buildStartSequence := inventory.GetBuildStartSequence()
	return func(ctx context.Context) error {
		if len(placements.toSend) > 0 {
			if err := ss.sendPlacements(ctx, placements.toSend); err != nil {
				return err
			}
		}
		if err := ss.prunePlacements(placements.unlisted); err != nil {
			return err
		}
		if err := ss.askStatuses(placements.unsavedStatuses); err != nil {
			return err
		}
		ss.builds.track(builds, buildStartSequence)
		return ss.reconcileBuilds(ctx)
	}, nil
}

// Matches the list limit of the SendStatuses message.
const statusChunkEntries = 1000

// askStatuses asks the agent for the status of each placement.
func (ss *syncSession) askStatuses(placementIDs []string) error {
	for ids := range slices.Chunk(placementIDs, statusChunkEntries) {
		if err := ss.sendFn(&agentv1.SyncResponse{Message: &agentv1.SyncResponse_SendStatuses{
			SendStatuses: &agentv1.SendStatuses{PlacementIds: ids},
		}}); err != nil {
			return fmt.Errorf("ask for placement statuses: %w", err)
		}
	}
	return nil
}

// savedStatus identifies a status saved at a desired revision; nil for a status without a fingerprint. The same
// status at another desired revision counts as unsaved.
func savedStatus(desiredRevision int64, fingerprint []byte) *string {
	if len(fingerprint) == 0 {
		return nil
	}
	return new(fmt.Sprintf("%d:%x", desiredRevision, fingerprint))
}

// statusUnsaved is whether the cluster holds a status that is not the saved one, of a placement whose statuses the
// API accepts.
func statusUnsaved(row genDb.ListClusterPlacementRevisionsRow, entry *agentv1.InventoryEntry) bool {
	current := savedStatus(row.DesiredRevision, entry.GetStatusFingerprint())
	if current == nil || row.DesiredDeleted || row.Suspended {
		return false
	}
	return row.SavedStatus == nil || *row.SavedStatus != *current
}

// placementInventory is what the API sends the cluster after an inventory.
type placementInventory struct {
	toSend          []uuid.UUID
	unsavedStatuses []string
	unlisted        unlistedPlacements
}

// unlistedPlacements are the placements a cluster holds that no message of the sync stream covers.
type unlistedPlacements struct {
	// orphans have no row.
	orphans []string
	// failedDeletes are deleted placements whose Delete failed on every attempt.
	failedDeletes []string
}

// recordPlacementInventory records the placements the inventory shows applied.
func (ss *syncSession) recordPlacementInventory(
	ctx context.Context,
	inventory *agentv1.Inventory,
) (placementInventory, error) {
	var result placementInventory
	observed := make(map[uuid.UUID]*agentv1.InventoryEntry, len(inventory.GetEntries()))
	for _, entry := range inventory.GetEntries() {
		id, err := uuid.Parse(entry.GetPlacementId())
		if err != nil {
			slog.WarnContext(ctx, "ignoring inventory entry with invalid placement id",
				"cluster_id", ss.clusterID,
				"placement_id", entry.GetPlacementId(),
			)
			continue
		}
		observed[id] = entry
	}

	var rows []genDb.ListClusterPlacementRevisionsRow
	err := withTx(ctx, ss.server.db, func(qtx *genDb.Queries) error {
		if err := lockSyncGeneration(ctx, qtx, ss.clusterID, ss.generation); err != nil {
			return err
		}
		var listErr error
		rows, listErr = qtx.ListClusterPlacementRevisions(ctx, ss.clusterID)
		if listErr != nil {
			return fmt.Errorf("list placements for inventory: %w", listErr)
		}
		result.toSend = nil
		for _, row := range rows {
			resend, recordErr := ss.recordInventoryEntry(ctx, qtx, row, observed[row.ID])
			if recordErr != nil {
				return recordErr
			}
			if resend {
				result.toSend = append(result.toSend, row.ID)
			}
		}
		return ss.recordJobHeldDeployments(ctx, qtx, observed)
	})
	if err != nil {
		return placementInventory{}, err
	}
	slog.InfoContext(ctx, "inventory reconciled",
		"cluster_id", ss.clusterID,
		"entries", len(observed),
		"placements", len(rows),
		"to_send", len(result.toSend),
	)
	for _, row := range rows {
		if observed[row.ID] != nil && row.DesiredDeleted && row.ApplyFailed {
			result.unlisted.failedDeletes = append(result.unlisted.failedDeletes, row.ID.String())
		}
		if statusUnsaved(row, observed[row.ID]) {
			result.unsavedStatuses = append(result.unsavedStatuses, row.ID.String())
		}
		delete(observed, row.ID)
	}
	for id := range observed {
		result.unlisted.orphans = append(result.unlisted.orphans, id.String())
	}
	return result, nil
}

// recordInventoryEntry records what one placement's inventory entry shows and reports whether to resend it.
func (ss *syncSession) recordInventoryEntry(
	ctx context.Context,
	qtx *genDb.Queries,
	row genDb.ListClusterPlacementRevisionsRow,
	entry *agentv1.InventoryEntry,
) (bool, error) {
	observedRevision := entry.GetRevision()
	action := diffInventory(placementRevision{
		id:               row.ID,
		desiredRevision:  row.DesiredRevision,
		desiredDeleted:   row.DesiredDeleted,
		suspended:        row.Suspended,
		appliedRevision:  row.AppliedRevision,
		observedRevision: observedRevision,
		observed:         entry != nil,
		envSecretPending: entry.GetEnvSecretPending(),
	})
	switch action {
	case inventorySend:
		return !row.SendHeld, nil
	case inventoryMarkApplied:
		return false, markApplied(ctx, qtx, ss.clusterID, row.ID, row.DesiredRevision)
	case inventoryAhead:
		return advancePastRevision(ctx, qtx, ss.clusterID, row.ID, row.DesiredRevision, observedRevision)
	case inventoryInSync:
	}
	return false, nil
}

func advancePastRevision(
	ctx context.Context,
	qtx *genDb.Queries,
	clusterID, placementID uuid.UUID,
	expectedRevision, observedRevision int64,
) (bool, error) {
	revision, err := qtx.AdvancePlacementPastRevision(ctx, genDb.AdvancePlacementPastRevisionParams{
		ObservedRevision: observedRevision,
		ID:               placementID,
		ClusterID:        clusterID,
		ExpectedRevision: expectedRevision,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("advance placement revision: %w", err)
	}
	slog.WarnContext(ctx, "cluster held a newer placement revision than desired; advanced past it",
		"cluster_id", clusterID,
		"placement_id", placementID,
		"observed_revision", observedRevision,
		"desired_revision", revision,
	)
	return true, nil
}

func markApplied(ctx context.Context, qtx *genDb.Queries, clusterID, placementID uuid.UUID, revision int64) error {
	err := qtx.MarkPlacementApplied(ctx, genDb.MarkPlacementAppliedParams{
		ID:              placementID,
		ClusterID:       clusterID,
		DesiredRevision: revision,
	})
	if err != nil {
		return fmt.Errorf("mark placement %s revision %d applied: %w", placementID, revision, err)
	}
	return nil
}

// agentReports makes the cluster's agent the producer of the events a report records.
func agentReports(ctx context.Context, clusterID uuid.UUID) context.Context {
	return events.WithProducer(ctx, events.Producer{Type: genDb.ProducerTypeAgent, ID: &clusterID})
}

// saveApplied saves the agent's report that it applied or deleted a placement, or could not.
func (s *AgentServer) saveApplied(
	ctx context.Context,
	clusterID uuid.UUID,
	generation int64,
	applied *agentv1.Applied,
) error {
	ctx = agentReports(ctx, clusterID)
	placementID, err := uuid.Parse(applied.GetPlacementId())
	if err != nil {
		return fmt.Errorf("%w: applied placement id: %w", errUnsavableReport, err)
	}
	if applied.GetError() != "" {
		return s.recordApplyError(ctx, clusterID, generation, placementID, applied)
	}
	revision := applied.GetRevision()
	var removed int32
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if lockErr := lockSyncGeneration(ctx, qtx, clusterID, generation); lockErr != nil {
			return lockErr
		}
		var deleteErr error
		removed, deleteErr = qtx.DeleteAppliedPlacement(ctx, genDb.DeleteAppliedPlacementParams{
			ID:              placementID,
			ClusterID:       clusterID,
			DesiredRevision: revision,
		})
		if deleteErr != nil {
			return fmt.Errorf("remove deleted placement: %w", deleteErr)
		}
		if removed > 0 {
			return nil
		}
		return markApplied(ctx, qtx, clusterID, placementID, revision)
	})
	if err != nil {
		return fmt.Errorf("record applied placement %s revision %d: %w", placementID, revision, err)
	}
	if removed > 0 {
		slog.InfoContext(ctx, "placement removed from cluster", "placement_id", placementID, "cluster_id", clusterID)
	}
	return nil
}

func (s *AgentServer) recordApplyError(
	ctx context.Context,
	clusterID uuid.UUID,
	generation int64,
	placementID uuid.UUID,
	applied *agentv1.Applied,
) error {
	revision := applied.GetRevision()
	errMessage := applied.GetError()
	slog.WarnContext(ctx, "placement failed to apply",
		"cluster_id", clusterID,
		"placement_id", placementID,
		"revision", revision,
		"retrying", applied.GetRetrying(),
		"error", errMessage,
	)

	err := withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if _, resourceErr := qtx.LockPlacementResource(
			ctx,
			genDb.LockPlacementResourceParams{ID: placementID, ClusterID: clusterID},
		); resourceErr != nil && !errors.Is(resourceErr, pgx.ErrNoRows) {
			return fmt.Errorf("lock apply resource: %w", resourceErr)
		}
		if lockErr := lockSyncGeneration(ctx, qtx, clusterID, generation); lockErr != nil {
			return lockErr
		}

		row, setErr := qtx.SetPlacementApplyError(ctx, genDb.SetPlacementApplyErrorParams{
			ID:                placementID,
			ClusterID:         clusterID,
			DesiredRevision:   revision,
			AppliedError:      &errMessage,
			Retrying:          applied.GetRetrying(),
			MaxAttempts:       s.config.ApplyAttempts,
			RetryDelaySeconds: s.config.ApplyRetryDelay,
		})
		if errors.Is(setErr, pgx.ErrNoRows) {
			return nil
		}
		if setErr != nil {
			return fmt.Errorf("record apply error: %w", setErr)
		}
		if !row.ApplyFailed || row.DesiredDeleted || row.Suspended || row.DeploymentID == nil {
			return nil
		}
		live := placementStatusNames(placementLiveStatuses...)
		cause := transitionCause{reason: string(loco.ProblemApplyFailed), message: errMessage}
		return advancePlacementStatus(ctx, qtx, *row.DeploymentID, clusterID, genDb.PlacementStatusFailed,
			live, cause)
	})
	if err != nil {
		return fmt.Errorf("record apply error of placement %s: %w", placementID, err)
	}
	return nil
}

// saveStatus saves a placement's status and what it changes about the placement's deployment.
func (s *AgentServer) saveStatus(
	ctx context.Context,
	clusterID uuid.UUID,
	generation int64,
	status *agentv1.PlacementStatus,
) error {
	ctx = agentReports(ctx, clusterID)
	placementID, err := uuid.Parse(status.GetPlacementId())
	if err != nil {
		return fmt.Errorf("%w: reported placement id: %w", errUnsavableReport, err)
	}
	if !validRolloutReport(ctx, status) {
		return nil
	}
	var saved genDb.UpdatePlacementStatusRow
	err = inTx(ctx, s.db, func(tx pgx.Tx) error {
		qtx := genDb.New(tx)
		// A revision raised after this read makes the saved value stale, and the next inventory asks again.
		placement, resourceErr := qtx.LockPlacementResource(ctx, genDb.LockPlacementResourceParams{
			ID: placementID, ClusterID: clusterID,
		})
		if errors.Is(resourceErr, pgx.ErrNoRows) {
			return nil
		}
		if resourceErr != nil {
			return fmt.Errorf("lock status resource: %w", resourceErr)
		}
		current, lockErr := qtx.LockClusterSyncGeneration(ctx, clusterID)
		if errors.Is(lockErr, pgx.ErrNoRows) {
			return nil
		}
		if lockErr != nil {
			return fmt.Errorf("lock sync generation: %w", lockErr)
		}
		if current != generation {
			return nil
		}
		var reportedID *uuid.UUID
		if status.GetDeploymentId() != "" {
			id, parseErr := uuid.Parse(status.GetDeploymentId())
			if parseErr != nil {
				return fmt.Errorf("%w: reported deployment id: %w", errUnsavableReport, parseErr)
			}
			reportedID = &id
		}
		row, updateErr := qtx.UpdatePlacementStatus(ctx, genDb.UpdatePlacementStatusParams{
			ObservedRevision:       status.GetObservedRevision(),
			ReportedDeploymentID:   reportedID,
			ReadyReplicas:          status.GetReadyReplicas(),
			VolumeSizeGib:          status.VolumeSizeGib,
			VolumeBackupAnsweredAt: optionalTime(status.GetVolumeBackupAnsweredAt()),
			SavedStatus:            savedStatus(placement.DesiredRevision, status.GetFingerprint()),
			ID:                     placementID,
			ClusterID:              clusterID,
		})
		if errors.Is(updateErr, pgx.ErrNoRows) {
			return nil
		}
		if updateErr != nil {
			return fmt.Errorf("update placement status: %w", updateErr)
		}
		saved = row
		if row.VolumeOutgrewSize {
			// Raising the stored size can fail after this transaction.
			if forgetErr := qtx.ForgetSavedStatus(ctx, genDb.ForgetSavedStatusParams{
				ResourceID: row.ResourceID, EnvironmentID: row.EnvironmentID,
			}); forgetErr != nil {
				return fmt.Errorf("forget status of an outgrown volume: %w", forgetErr)
			}
		}
		if job := status.GetJob(); job != nil {
			if setErr := qtx.SetPlacementJobNextRun(ctx, genDb.SetPlacementJobNextRunParams{
				ID: placementID, ClusterID: clusterID, NextRunAt: optionalTime(job.GetNextRunAt()),
			}); setErr != nil {
				return fmt.Errorf("set next job run: %w", setErr)
			}
		}
		if backupsErr := saveVolumeBackups(ctx, qtx, placementID, row, status.GetVolumeBackups()); backupsErr != nil {
			return backupsErr
		}
		if reportErr := s.applyPlacementReport(ctx, qtx, clusterID, placementID, status, row); reportErr != nil {
			return reportErr
		}
		return recordRegionStatuses(
			ctx,
			tx,
			row.ResourceID,
			ClusterSilentAfter(s.heartbeatInterval),
		)
	})
	if err != nil {
		return fmt.Errorf("record status of placement %s: %w", placementID, err)
	}
	if saved.VolumeOutgrewSize {
		if raiseErr := s.raiseVolumeSize(ctx, saved.ResourceID, saved.EnvironmentID); raiseErr != nil {
			// The next inventory asks for the status again. An error would end the stream that serves the whole cluster.
			slog.ErrorContext(ctx, "could not store the size of a volume's disk",
				"resource_id", saved.ResourceID, "environment_id", saved.EnvironmentID, "error", raiseErr)
		}
	}
	return nil
}

// applyPlacementReport records the rollout a placement's report describes and advances the
// placement's deployment.
func (*AgentServer) applyPlacementReport(
	ctx context.Context,
	qtx *genDb.Queries,
	clusterID, placementID uuid.UUID,
	status *agentv1.PlacementStatus,
	row genDb.UpdatePlacementStatusRow,
) error {
	reason := status.GetProblem().GetReason()
	// A revision without a problem has not recovered until it serves; a job's runs report
	// their own failures.
	currentService := status.GetJob() == nil && status.GetObservedRevision() == row.DesiredRevision
	if currentService && (reason != "" || status.GetAvailable()) {
		since := time.Now()
		if reported := status.GetProblem().GetSince(); reported != nil {
			since = reported.AsTime()
		}
		changed, changeErr := qtx.ChangePlacementProblemReason(ctx, genDb.ChangePlacementProblemReasonParams{
			ID: placementID, Reason: reason, Since: since,
		})
		if changeErr != nil {
			return fmt.Errorf("change placement problem: %w", changeErr)
		}
		if changed > 0 {
			observed := events.Observation{
				Type:          events.ResourceRecovered,
				Producer:      &events.Producer{Type: genDb.ProducerTypeAgent, ID: &clusterID},
				ResourceID:    &row.ResourceID,
				EnvironmentID: &row.EnvironmentID,
				DeploymentID:  row.DeploymentID,
				SubjectType:   events.SubjectResource,
				SubjectID:     &row.ResourceID,
				Data: map[string]any{
					events.FieldPlacementID: placementID.String(),
					events.FieldRegion:      row.Region,
				},
			}
			if reason != "" {
				observed.Type, observed.Reason = events.ResourceDegraded, reason
				observed.Message = problemSentence(status.GetProblem())
				maps.Copy(observed.Data, problemData(status.GetProblem()))
				if since := status.GetProblem().GetSince(); since != nil {
					observed.OccurredAt = since.AsTime()
				}
			}
			if recordErr := events.Observe(ctx, qtx, observed); recordErr != nil {
				return recordErr
			}
		}
	}

	// A placement the controller has not reconciled yet reports no deployment ID.
	if status.GetDeploymentId() == "" &&
		(row.DeploymentID == nil || status.GetObservedRevision() != row.DesiredRevision) {
		data, err := json.Marshal(rolloutSnapshot{PlacementID: status.GetPlacementId(),
			Replicas: status.GetReplicas(), Problem: status.GetProblem(), DesiredReplicas: status.GetDesiredReplicas()})
		if err != nil {
			return err
		}
		return qtx.StorePlacementObservation(
			ctx,
			genDb.StorePlacementObservationParams{
				ID:               placementID,
				ClusterID:        clusterID,
				Snapshot:         data,
				PreviousRevision: row.PreviousRevision,
			},
		)
	}
	deployment, captureErr := capturePlacementRollout(ctx, qtx, clusterID, row, status)
	if captureErr != nil {
		return captureErr
	}
	if row.DeploymentID == nil || deployment.ID != *row.DeploymentID ||
		status.GetObservedRevision() != row.DesiredRevision {
		return nil
	}
	return advanceReportedPlacement(ctx, qtx, clusterID, deployment.ID, status)
}

func advanceReportedPlacement(
	ctx context.Context, qtx *genDb.Queries, clusterID, deploymentID uuid.UUID,
	status *agentv1.PlacementStatus,
) error {
	placement, getErr := qtx.GetDeploymentPlacement(ctx, genDb.GetDeploymentPlacementParams{
		DeploymentID: deploymentID, ClusterID: clusterID,
	})
	if getErr != nil {
		return fmt.Errorf("read deployment placement: %w", getErr)
	}
	before, getErr := qtx.GetDeploymentByID(ctx, deploymentID)
	if getErr != nil {
		return getErr
	}
	next := nextPlacementStatus(placement.Status, status)
	changed := next != placement.Status
	if changed {
		if _, err := qtx.SetPlacementPhase(ctx, genDb.SetPlacementPhaseParams{
			Status:       next,
			DeploymentID: deploymentID,
			ClusterID:    clusterID,
			FromStatuses: placementStatusNames(placement.Status),
		}); err != nil {
			return err
		}
	}
	var deployed int64
	var err error
	runningDeployed := next == genDb.PlacementStatusRunning && status.GetDeployed()
	if runningDeployed {
		deployed, err = qtx.MarkPlacementDeployed(
			ctx,
			genDb.MarkPlacementDeployedParams{DeploymentID: deploymentID, ClusterID: clusterID},
		)
		if err != nil {
			return fmt.Errorf("record region deployed: %w", err)
		}
	}
	finished := runningDeployed || (changed && next == genDb.PlacementStatusFailed)
	if finished {
		if err := qtx.RecordRegionFinish(
			ctx,
			genDb.RecordRegionFinishParams{DeploymentID: deploymentID, ClusterID: clusterID},
		); err != nil {
			return fmt.Errorf("record region finish: %w", err)
		}
	}
	if changed || deployed > 0 {
		if err := recordDeploymentStatus(ctx, qtx, before, reportCause(status)); err != nil {
			return err
		}
	}
	if runningDeployed {
		return finalizeSupersededDeployments(ctx, qtx, deploymentID)
	}
	return nil
}

// transitionCause is why a placement moved: the reason and message events carry and, when the
// controller stopped the revision, the stop.
type transitionCause struct {
	reason  string
	message string
	// problem is the cluster's report; its sentence replaces message.
	problem *agentv1.ProblemReport
	stopped *agentv1.StoppedRevision
}

// reportCause is why a placement report moves its deployment: the problem the controller
// reported, which names the reason it stopped the revision when it did, or else the stop's reason.
func reportCause(report *agentv1.PlacementStatus) transitionCause {
	reason := report.GetProblem().GetReason()
	if stop := report.GetStopped().GetReason(); reason == "" && stop != agentv1.StopReason_STOP_REASON_UNSPECIFIED {
		reason = strings.ToLower(strings.TrimPrefix(stop.String(), "STOP_REASON_"))
	}
	return transitionCause{reason: reason, problem: report.GetProblem(), stopped: report.GetStopped()}
}

func (c transitionCause) eventMessage() string {
	if c.problem != nil {
		return problemSentence(c.problem)
	}
	return c.message
}

// advancePlacementStatus moves one region of a deployment to status and records the
// deployment's aggregate transition.
func advancePlacementStatus(
	ctx context.Context,
	qtx *genDb.Queries,
	deploymentID, clusterID uuid.UUID,
	status genDb.PlacementStatus,
	from []string,
	cause transitionCause,
) error {
	before, err := qtx.GetDeploymentByID(ctx, deploymentID)
	if err != nil {
		return fmt.Errorf("read placement transition: %w", err)
	}
	changed, err := qtx.SetPlacementPhase(ctx, genDb.SetPlacementPhaseParams{
		Status: status, DeploymentID: deploymentID, ClusterID: clusterID, FromStatuses: from,
	})
	if err != nil {
		return fmt.Errorf("advance placement status: %w", err)
	}
	if changed == 0 {
		return nil
	}
	if status == genDb.PlacementStatusFailed {
		if err := qtx.RecordRegionFinish(
			ctx,
			genDb.RecordRegionFinishParams{DeploymentID: deploymentID, ClusterID: clusterID},
		); err != nil {
			return err
		}
	}
	return recordDeploymentStatus(ctx, qtx, before, cause)
}

// recordDeploymentStatus recomputes a deployment's aggregate status from its placements and
// records deployment.failed on that transition.
func recordDeploymentStatus(
	ctx context.Context,
	qtx *genDb.Queries,
	before genDb.Deployment,
	cause transitionCause,
) error {
	id := before.ID
	status, err := finishDeploymentTransition(ctx, qtx, before)
	if err != nil {
		return fmt.Errorf("recompute deployment status: %w", err)
	}
	if status.Status != genDb.DeploymentStatusFailed || status.PreviousStatus == status.Status {
		return nil
	}
	return recordDeploymentEvent(ctx, qtx, id, events.DeploymentFailed, status, cause)
}

// recordDeploymentEvent records a deployment event of kind with the regions its status names. A volume that
// is being deleted records no failure.
func recordDeploymentEvent(
	ctx context.Context,
	qtx *genDb.Queries,
	id uuid.UUID,
	kind string,
	status deploymentStatusChange,
	cause transitionCause,
) error {
	d, err := qtx.GetDeploymentEvent(ctx, id)
	if err != nil {
		return fmt.Errorf("get deployment event context: %w", err)
	}
	placements, err := qtx.ListDeploymentPlacements(ctx, id)
	if err != nil {
		return fmt.Errorf("list deployment placements: %w", err)
	}
	failed := status.Status == genDb.DeploymentStatusFailed
	if failed && d.VolumeDeleting {
		return nil
	}
	regions := []string{}
	for _, placement := range placements {
		if placement.Status == genDb.PlacementStatusCanceled ||
			failed && placement.Status != genDb.PlacementStatusFailed {
			continue
		}
		regions = append(regions, placement.Region)
	}
	data := map[string]any{
		events.FieldDeploymentID:  id.String(),
		events.FieldResourceID:    d.ResourceID.String(),
		events.FieldEnvironmentID: d.EnvironmentID.String(),
		events.FieldRegions:       regions,
		events.FieldResourceName:  d.ResourceName,
	}
	if cause.problem != nil {
		maps.Copy(data, problemData(cause.problem))
	}
	if restarts := cause.stopped.GetRestarts(); restarts > 0 {
		data[events.FieldRestarts] = restarts
	}
	if d.BuildID != nil {
		data[events.FieldBuildID] = d.BuildID.String()
	}
	observed := events.Observation{
		Type:          kind,
		ResourceID:    &d.ResourceID,
		EnvironmentID: &d.EnvironmentID,
		SubjectType:   events.SubjectDeployment,
		SubjectID:     &id,
		Reason:        cause.reason,
		Message:       cause.eventMessage(),
		Data:          data,
	}
	if at := cause.stopped.GetAt(); at != nil {
		observed.OccurredAt = at.AsTime()
	}
	if err := events.Observe(ctx, qtx, observed); err != nil {
		return err
	}
	return nil
}
