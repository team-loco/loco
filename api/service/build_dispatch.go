package service

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"buf.build/go/protovalidate"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/advisorylock"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	buildSourceURLTTL         = time.Hour
	buildMissingMessage       = "the cluster no longer has this build"
	buildFailedMessage        = "the build failed"
	buildCanceledMessage      = "the build was canceled on the cluster"
	buildRunningMessage       = "running"
	buildSucceededMessage     = "succeeded"
	buildMissingDigestMessage = "the build reported success without an image digest"
	buildsDisabledMessage     = "builds are not enabled on the cluster this build was queued on"
)

var errBuildLeftQueue = errors.New("the build is no longer queued on this cluster")

type buildTracker struct {
	started  map[uuid.UUID]uint64
	active   map[uuid.UUID]struct{}
	canceled map[uuid.UUID]struct{}
	sequence uint64
	// starting is set while a start of queued builds is queued; startAgain asks for another once it settles.
	starting   bool
	startAgain bool
}

func newBuildTracker() buildTracker {
	return buildTracker{
		started:  make(map[uuid.UUID]uint64),
		active:   make(map[uuid.UUID]struct{}),
		canceled: make(map[uuid.UUID]struct{}),
	}
}

func buildPhaseFinished(phase agentv1.BuildPhase) bool {
	switch phase {
	case agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED:
		return true
	case agentv1.BuildPhase_BUILD_PHASE_FAILED:
		return true
	case agentv1.BuildPhase_BUILD_PHASE_CANCELED:
		return true
	default:
		return false
	}
}

func buildStatusFinished(status genDb.BuildStatus) bool {
	switch status {
	case genDb.BuildStatusSucceeded:
		return true
	case genDb.BuildStatusFailed:
		return true
	case genDb.BuildStatusCanceled:
		return true
	default:
		return false
	}
}

func sortedIDs(set map[uuid.UUID]struct{}) []uuid.UUID {
	keys := maps.Keys(set)
	ids := slices.Collect(keys)
	slices.SortFunc(ids, func(a, b uuid.UUID) int {
		return bytes.Compare(a[:], b[:])
	})
	return ids
}

func (ss *syncSession) reconcileBuilds(ctx context.Context) error {
	if err := ss.startQueuedBuilds(ctx); err != nil {
		return err
	}
	return ss.cancelStaleBuilds(ctx)
}

// startQueuedBuilds queues sending the cluster's queued builds; one start runs at a time.
func (ss *syncSession) startQueuedBuilds(ctx context.Context) error {
	if ss.server.sources == nil {
		return nil
	}
	if ss.builds.starting {
		ss.builds.startAgain = true
		return nil
	}
	ss.builds.starting = true
	// A held queued build still needs fresh credentials on this stream, even if inventory arrives first.
	skip := maps.Clone(ss.builds.started)
	return ss.queueReport(ctx, func(ctx context.Context) (settleFunc, error) {
		if err := ss.prepareQueuedBuilds(ctx, skip); err != nil {
			return nil, err
		}
		return func(ctx context.Context) error {
			ss.builds.starting = false
			if ss.builds.startAgain {
				ss.builds.startAgain = false
				if err := ss.startQueuedBuilds(ctx); err != nil {
					return err
				}
			}
			return ss.cancelStaleBuilds(ctx)
		}, nil
	})
}

// prepareQueuedBuilds fails queued builds on a cluster that runs none, or settles a send for each queued build
// not in skip.
func (ss *syncSession) prepareQueuedBuilds(ctx context.Context, skip map[uuid.UUID]uint64) error {
	clusterID := ss.clusterID
	role, err := ss.server.queries.GetClusterRole(ctx, clusterID)
	if err != nil {
		return fmt.Errorf("check whether the cluster accepts builds: %w", err)
	}
	if !runsBuilds(role) {
		return ss.server.failClusterBuilds(ctx, ss.generation, genDb.FailClusterBuildsParams{
			ClusterID:      &clusterID,
			PreviousStatus: genDb.BuildStatusQueued,
			Held:           []uuid.UUID{},
			Message:        buildsDisabledMessage,
		})
	}
	queued, err := ss.server.queries.ListQueuedClusterBuilds(ctx, &clusterID)
	if err != nil {
		return fmt.Errorf("list queued builds: %w", err)
	}
	for _, build := range queued {
		if _, held := skip[build.ID]; held {
			continue
		}
		msg, msgErr := ss.server.startBuildMessage(ctx, clusterID, build)
		if errors.Is(msgErr, errBuildLeftQueue) {
			slog.InfoContext(ctx, "build left the queue before it was sent",
				"cluster_id", ss.clusterID,
				"build_id", build.ID,
			)
			continue
		}
		if msgErr != nil {
			slog.ErrorContext(ctx, "failed to prepare build for the cluster",
				"cluster_id", ss.clusterID,
				"build_id", build.ID,
				"error", msgErr,
			)
			continue
		}
		ss.addSettled(ss.sendBuildStart(build, msg))
	}
	return nil
}

// sendBuildStart sends a prepared build that is still queued on the cluster and not yet sent.
func (ss *syncSession) sendBuildStart(build genDb.ListQueuedClusterBuildsRow, msg *agentv1.SyncResponse) settleFunc {
	return func(ctx context.Context) error {
		if _, sent := ss.builds.started[build.ID]; sent {
			return nil
		}
		rows, err := ss.server.queries.ListBuildStatesByIDs(ctx, []uuid.UUID{build.ID})
		if err != nil {
			return fmt.Errorf("check build %s is still queued: %w", build.ID, err)
		}
		if len(rows) == 0 || !ss.queuedHere(rows[0]) {
			return nil
		}
		ss.builds.sequence++
		msg.GetStartBuild().Sequence = ss.builds.sequence
		if err := ss.sendFn(msg); err != nil {
			return fmt.Errorf("send build %s: %w", build.ID, err)
		}
		ss.builds.started[build.ID] = ss.builds.sequence
		ss.builds.active[build.ID] = struct{}{}
		slog.InfoContext(ctx, "build sent to cluster",
			"cluster_id", ss.clusterID,
			"build_id", build.ID,
			"cache_ref", build.CacheRef,
		)
		return nil
	}
}

func (s *AgentServer) startBuildMessage(
	ctx context.Context,
	clusterID uuid.UUID,
	build genDb.ListQueuedClusterBuildsRow,
) (*agentv1.SyncResponse, error) {
	sourceURL, err := s.sources.PresignGet(ctx, build.SourceKey, buildSourceURLTTL)
	if err != nil {
		return nil, fmt.Errorf("presign source: %w", err)
	}
	buildID := build.ID.String()
	workspaceID := build.WorkspaceID.String()
	organizationID := build.OrgID.String()
	resourceID := build.ResourceID.String()
	registryCredential, err := s.buildRegistryCredential(ctx, clusterID, build.ID)
	if err != nil {
		return nil, err
	}
	return &agentv1.SyncResponse{
		Message: &agentv1.SyncResponse_StartBuild{
			StartBuild: &agentv1.StartBuild{
				Platform:           build.Platform,
				BuildId:            buildID,
				OrganizationId:     organizationID,
				WorkspaceId:        workspaceID,
				ResourceId:         resourceID,
				SourceUrl:          sourceURL,
				DockerfilePath:     build.DockerfilePath,
				Context:            build.Context,
				ImageRepository:    build.ImageRepository,
				CacheRef:           build.CacheRef,
				RegistryCredential: registryCredential,
				Traceparent:        build.Traceparent,
			},
		},
	}, nil
}

func (s *AgentServer) buildRegistryCredential(
	ctx context.Context,
	clusterID, buildID uuid.UUID,
) (string, error) {
	if !s.config.RegistryTokenMode {
		return "", nil
	}
	secret, hash := newRegistrySecret()
	created, err := s.queries.CreateBuildRegistryCredential(ctx, genDb.CreateBuildRegistryCredentialParams{
		SecretHash: hash,
		BuildID:    buildID,
		ClusterID:  clusterID,
	})
	if err != nil {
		return "", fmt.Errorf("store registry credential: %w", err)
	}
	if created == 0 {
		return "", errBuildLeftQueue
	}
	return secret, nil
}

func (ss *syncSession) cancelStaleBuilds(ctx context.Context) error {
	pending := make(map[uuid.UUID]struct{}, len(ss.builds.active))
	for id := range ss.builds.active {
		if _, sent := ss.builds.canceled[id]; !sent {
			pending[id] = struct{}{}
		}
	}
	if len(pending) == 0 {
		return nil
	}

	ids := sortedIDs(pending)
	rows, err := ss.server.queries.ListBuildStatesByIDs(ctx, ids)
	if err != nil {
		return fmt.Errorf("load builds held by the cluster: %w", err)
	}
	states := make(map[uuid.UUID]genDb.ListBuildStatesByIDsRow, len(rows))
	for _, row := range rows {
		states[row.ID] = row
	}

	for _, id := range ids {
		row, known := states[id]
		if known && ss.wantsBuild(row) {
			continue
		}
		if ss.isFinishing(id) {
			continue
		}
		buildID := id.String()
		msg := &agentv1.SyncResponse{
			Message: &agentv1.SyncResponse_CancelBuild{
				CancelBuild: &agentv1.CancelBuild{BuildId: buildID},
			},
		}
		if sendErr := ss.sendFn(msg); sendErr != nil {
			return fmt.Errorf("send build cancel %s: %w", id, sendErr)
		}
		ss.builds.canceled[id] = struct{}{}
		slog.InfoContext(ctx, "build cancel sent to cluster", "cluster_id", ss.clusterID, "build_id", id)
	}
	return nil
}

func (ss *syncSession) wantsBuild(row genDb.ListBuildStatesByIDsRow) bool {
	if row.ClusterID == nil || *row.ClusterID != ss.clusterID {
		return false
	}
	return !buildStatusFinished(row.Status)
}

func (ss *syncSession) queuedHere(row genDb.ListBuildStatesByIDsRow) bool {
	return ss.wantsBuild(row) && row.Status == genDb.BuildStatusQueued
}

// buildInventory is the builds a cluster's inventory lists: every build it holds, and those still running.
type buildInventory struct {
	held   []uuid.UUID
	active map[uuid.UUID]struct{}
}

func readBuildInventory(ctx context.Context, clusterID uuid.UUID, builds []*agentv1.InventoryBuild) buildInventory {
	inventory := buildInventory{
		held:   make([]uuid.UUID, 0, len(builds)),
		active: make(map[uuid.UUID]struct{}, len(builds)),
	}
	for _, build := range builds {
		if err := protovalidate.Validate(build); err != nil {
			slog.WarnContext(ctx, "ignoring invalid build inventory entry",
				"cluster_id", clusterID,
				"build_id", build.GetBuildId(),
				"error", err,
			)
			continue
		}
		id, err := uuid.Parse(build.GetBuildId())
		if err != nil {
			continue
		}
		inventory.held = append(inventory.held, id)
		if !buildPhaseFinished(build.GetPhase()) {
			inventory.active[id] = struct{}{}
		}
	}
	return inventory
}

// track preserves starts the agent had not processed before taking inventory.
func (t *buildTracker) track(inventory buildInventory, sequence uint64) {
	held := make(map[uuid.UUID]struct{}, len(inventory.held))
	for _, id := range inventory.held {
		held[id] = struct{}{}
	}
	canceled := make(map[uuid.UUID]struct{})
	for id, sent := range t.started {
		if sent > sequence {
			if _, active := t.active[id]; active {
				inventory.active[id] = struct{}{}
			}
			if _, cancelSent := t.canceled[id]; cancelSent {
				canceled[id] = struct{}{}
			}
			continue
		}
		if _, ok := held[id]; !ok {
			delete(t.started, id)
		}
	}
	t.active = inventory.active
	t.canceled = canceled
}

// failClusterBuilds fails the builds params selects, unless a stream newer than generation owns the cluster.
func (s *AgentServer) failClusterBuilds(
	ctx context.Context,
	generation int64,
	params genDb.FailClusterBuildsParams,
) error {
	var failed []genDb.FailClusterBuildsRow
	err := withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if err := lockSyncGeneration(ctx, qtx, *params.ClusterID, generation); err != nil {
			return err
		}
		rows, err := qtx.FailClusterBuilds(ctx, params)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if err := FinishBuildDeployments(ctx, qtx, row.ID); err != nil {
				return err
			}
			if err := events.ObserveBuild(ctx, qtx, row.ID, row.ResourceID, events.Observation{
				Type: events.BuildFailed, Reason: events.BuildFailureBuild, Message: params.Message,
			}); err != nil {
				return err
			}
		}
		failed = rows
		return nil
	})
	if err != nil {
		return fmt.Errorf("fail %s builds on cluster %s: %w", params.PreviousStatus, params.ClusterID, err)
	}

	sources := make([]buildSource, 0, len(failed))
	for _, row := range failed {
		slog.WarnContext(ctx, "build marked failed",
			"cluster_id", params.ClusterID,
			"build_id", row.ID,
			"reason", params.Message,
		)
		sources = append(sources, buildSource{id: row.ID, key: row.SourceKey})
	}
	deleteBuildSources(ctx, s.queries, s.sources, sources...)
	return nil
}

// applyBuildStatus records a build report; a finished build counts as finishing until it settles.
func (ss *syncSession) applyBuildStatus(ctx context.Context, status *agentv1.BuildStatus) (settleFunc, error) {
	// The builder reports the build, and the events of the deployments waiting for it.
	ctx = events.WithProducer(ctx, events.Producer{Type: genDb.ProducerTypeBuilder, ID: &ss.clusterID})
	if err := protovalidate.Validate(status); err != nil {
		slog.WarnContext(ctx, "ignoring invalid build status",
			"cluster_id", ss.clusterID,
			"build_id", status.GetBuildId(),
			"error", err,
		)
		return nil, nil
	}
	// PostgreSQL text holds no NUL.
	status.Message = strings.ReplaceAll(status.GetMessage(), "\x00", "")
	rawID := status.GetBuildId()
	id, err := uuid.Parse(rawID)
	if err != nil {
		slog.WarnContext(ctx, "ignoring build status with an invalid build id",
			"cluster_id", ss.clusterID,
			"build_id", rawID,
			"error", err,
		)
		return nil, nil
	}
	finished := buildPhaseFinished(status.GetPhase())
	if finished {
		ss.setFinishing(id, true)
	}
	if err := ss.server.recordBuildStatus(ctx, ss.clusterID, ss.generation, id, status); err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		if finished {
			delete(ss.builds.active, id)
			ss.setFinishing(id, false)
		} else {
			ss.builds.active[id] = struct{}{}
		}
		return ss.cancelStaleBuilds(ctx)
	}, nil
}

func (ss *syncSession) setFinishing(id uuid.UUID, finishing bool) {
	ss.settledMu.Lock()
	defer ss.settledMu.Unlock()
	if finishing {
		ss.finishing[id] = struct{}{}
	} else {
		delete(ss.finishing, id)
	}
}

func (ss *syncSession) isFinishing(id uuid.UUID) bool {
	ss.settledMu.Lock()
	defer ss.settledMu.Unlock()
	_, ok := ss.finishing[id]
	return ok
}

func (s *AgentServer) recordBuildStatus(
	ctx context.Context,
	clusterID uuid.UUID,
	generation int64,
	buildID uuid.UUID,
	status *agentv1.BuildStatus,
) error {
	stage := status.GetStage()
	if stage != "" && !slices.Contains(loco.BuildStages, loco.BuildStage(stage)) {
		slog.DebugContext(ctx, "ignoring invalid build stage", "build_id", buildID, "stage", stage)
		stage = ""
	}
	var stageSince time.Time
	if status.GetStageSince() != nil {
		stageSince = status.GetStageSince().AsTime()
	}
	var finished *buildSource
	err := withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if err := lockBuildForStatus(ctx, qtx, buildID, status.GetPhase()); err != nil {
			return err
		}
		previous, getErr := qtx.LockBuild(ctx, buildID)
		if errors.Is(getErr, pgx.ErrNoRows) {
			return nil
		}
		if getErr != nil {
			return getErr
		}
		if previous.ClusterID == nil || *previous.ClusterID != clusterID || buildStatusFinished(previous.Status) {
			return nil
		}
		if err := lockSyncGeneration(ctx, qtx, clusterID, generation); err != nil {
			return err
		}
		if stage != "" && stage != previous.Stage {
			if err := qtx.UpdateBuildStage(ctx, genDb.UpdateBuildStageParams{ID: buildID, Stage: stage}); err != nil {
				return err
			}
		}
		builder := events.Producer{Type: genDb.ProducerTypeBuilder, ID: &clusterID}
		switch status.GetPhase() {
		case agentv1.BuildPhase_BUILD_PHASE_PENDING:
			if status.GetMessage() != "" {
				if _, err := qtx.UpdateQueuedBuildMessage(
					ctx,
					genDb.UpdateQueuedBuildMessageParams{
						ID:        buildID,
						ClusterID: &clusterID,
						Message:   status.GetMessage(),
					},
				); err != nil {
					return err
				}
			}
		case agentv1.BuildPhase_BUILD_PHASE_RUNNING:
			if _, err := qtx.MarkBuildRunning(
				ctx,
				genDb.MarkBuildRunningParams{
					ID:        buildID,
					ClusterID: &clusterID,
					Message:   cmp.Or(status.GetMessage(), buildRunningMessage),
				},
			); err != nil {
				return err
			}
		case agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED,
			agentv1.BuildPhase_BUILD_PHASE_FAILED,
			agentv1.BuildPhase_BUILD_PHASE_CANCELED:
			params, publicFailure := buildFinishParams(status)
			finishedAt := time.Time{}
			if status.GetFinishedAt() != nil {
				finishedAt = status.GetFinishedAt().AsTime()
			}
			params.ID, params.ClusterID = buildID, &clusterID
			row, err := qtx.FinishBuild(ctx, params)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			finished = &buildSource{id: row.ID, key: row.SourceKey}
			if err := observeBuildOutcome(ctx, qtx, builder, row, params, publicFailure, finishedAt); err != nil {
				return err
			}
		default:
			return nil
		}
		current, getErr := qtx.GetBuildByID(ctx, buildID)
		if getErr != nil {
			return getErr
		}
		return updateBuildingDeployments(
			ctx,
			qtx,
			current,
			buildActivity(previous, current, stageSince),
			s.config.ServiceDefaults,
		)
	})
	if err != nil {
		return fmt.Errorf("record build %s status: %w", buildID, err)
	}
	if finished != nil {
		deleteBuildSources(ctx, s.queries, s.sources, *finished)
	}
	return nil
}

// lockBuildForStatus locks the build's resource, first taking the digest lock the image sweeper holds while it deletes.
func lockBuildForStatus(ctx context.Context, qtx *genDb.Queries, buildID uuid.UUID, phase agentv1.BuildPhase) error {
	if phase == agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED {
		if err := qtx.LockBuildResourceDigests(ctx, genDb.LockBuildResourceDigestsParams{
			Class:   advisorylock.BuildDigests,
			BuildID: buildID,
		}); err != nil {
			return fmt.Errorf("lock resource digests: %w", err)
		}
	}
	return qtx.LockBuildResource(ctx, buildID)
}

// observeBuildOutcome records the builder's report that a build succeeded or failed.
func observeBuildOutcome(
	ctx context.Context,
	qtx *genDb.Queries,
	builder events.Producer,
	row genDb.FinishBuildRow,
	params genDb.FinishBuildParams,
	failure string,
	finishedAt time.Time,
) error {
	outcome := events.Observation{Producer: &builder, OccurredAt: finishedAt}
	switch params.Status {
	case genDb.BuildStatusSucceeded:
		outcome.Type = events.BuildSucceeded
		outcome.Data = map[string]any{events.FieldImageDigest: *params.ImageDigest}
	case genDb.BuildStatusFailed:
		outcome.Type, outcome.Reason, outcome.Message = events.BuildFailed, events.BuildFailureBuild, failure
	default:
		return nil
	}
	return events.ObserveBuild(ctx, qtx, row.ID, row.ResourceID, outcome)
}

func buildFinishParams(status *agentv1.BuildStatus) (genDb.FinishBuildParams, string) {
	params := genDb.FinishBuildParams{}
	publicFailure := buildFailedMessage
	switch status.GetPhase() {
	case agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED:
		if digest := status.GetImageDigest(); digest != "" {
			params.Status = genDb.BuildStatusSucceeded
			params.ImageDigest = &digest
			params.StartCommand = status.StartCommand
			params.Message = cmp.Or(status.GetMessage(), buildSucceededMessage)
			if cache := status.GetCacheDigest(); cache != "" {
				params.CacheDigest = &cache
			}
		} else {
			params.Status = genDb.BuildStatusFailed
			params.Message = buildMissingDigestMessage
			publicFailure = buildMissingDigestMessage
		}
	case agentv1.BuildPhase_BUILD_PHASE_FAILED:
		params.Status = genDb.BuildStatusFailed
		params.Message = cmp.Or(status.GetMessage(), buildFailedMessage)
		if detail := status.GetMessage(); detail != "" {
			publicFailure = buildFailedMessage + " " + detail
		}
	case agentv1.BuildPhase_BUILD_PHASE_CANCELED:
		params.Status = genDb.BuildStatusCanceled
		params.Message = cmp.Or(status.GetMessage(), buildCanceledMessage)
	}
	return params, publicFailure
}
