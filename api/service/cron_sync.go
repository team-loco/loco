package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

// applyCronRun records a run report and acknowledges it once the commit holds.
func (ss *syncSession) applyCronRun(ctx context.Context, report *agentv1.CronRunReport) (settleFunc, error) {
	if err := protovalidate.Validate(report); err != nil {
		slog.WarnContext(ctx, "ignoring an invalid cron run report", "cluster_id", ss.clusterID, "error", err)
		return nil, nil
	}
	outcome, err := ss.server.recordCronRun(ctx, ss.clusterID, ss.generation, report)
	if err != nil {
		return nil, err
	}
	ack := &agentv1.SyncResponse{Message: &agentv1.SyncResponse_CronRunAck{CronRunAck: &agentv1.CronRunAck{
		JobUid: report.GetJobUid(), Outcome: outcome,
	}}}
	return func(context.Context) error { return ss.sendFn(ack) }, nil
}

// applyCronMissed records missed ticks and acknowledges them once the commit holds.
func (ss *syncSession) applyCronMissed(ctx context.Context, report *agentv1.CronMissedReport) (settleFunc, error) {
	if err := protovalidate.Validate(report); err != nil {
		slog.WarnContext(ctx, "ignoring an invalid cron missed report", "cluster_id", ss.clusterID, "error", err)
		return nil, nil
	}
	if err := ss.server.recordCronMissed(ctx, ss.clusterID, ss.generation, report); err != nil {
		return nil, err
	}
	saved := make([]*timestamppb.Timestamp, 0, len(report.GetTicks()))
	for _, tick := range report.GetTicks() {
		saved = append(saved, tick.GetScheduledAt())
	}
	ack := &agentv1.SyncResponse{Message: &agentv1.SyncResponse_CronMissedAck{CronMissedAck: &agentv1.CronMissedAck{
		PlacementId: report.GetPlacementId(), ScheduledAt: saved,
	}}}
	return func(context.Context) error { return ss.sendFn(ack) }, nil
}

// recordCronHeldDeployments records the deployments the inventory's cron placements still run Jobs of.
func (ss *syncSession) recordCronHeldDeployments(
	ctx context.Context,
	observed map[uuid.UUID]*agentv1.InventoryEntry,
) error {
	held := map[string][]string{}
	for id, entry := range observed {
		if ids := entry.GetCronDeploymentIds(); len(ids) > 0 {
			held[id.String()] = ids
		}
	}
	encoded, err := json.Marshal(held)
	if err != nil {
		return fmt.Errorf("encode held cron deployments: %w", err)
	}
	if err := ss.server.queries.SetCronHeldDeployments(ctx, genDb.SetCronHeldDeploymentsParams{
		ClusterID: ss.clusterID, Held: encoded,
	}); err != nil {
		return fmt.Errorf("record held cron deployments: %w", err)
	}
	return nil
}

// recordCronRun saves a run report and returns the outcome the run holds after the commit. A
// report whose placement, resource or manual run is gone is dropped and answered as canceled.
func (s *AgentServer) recordCronRun(
	ctx context.Context,
	clusterID uuid.UUID,
	generation int64,
	report *agentv1.CronRunReport,
) (deploymentv1.CronRunOutcome, error) {
	ctx = agentReports(ctx, clusterID)
	discarded := deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_CANCELED
	saved := discarded
	err := withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		placement, found, err := lockCronPlacement(ctx, qtx, clusterID, generation, report.GetPlacementId())
		if err != nil || !found {
			return err
		}
		run, err := saveCronRun(ctx, qtx, placement, report)
		if err != nil || run.id == uuid.Nil {
			return err
		}
		for _, attempt := range report.GetAttempts() {
			if attemptErr := qtx.UpsertCronRunAttempt(ctx, genDb.UpsertCronRunAttemptParams{
				RunID: run.id, PodUid: attempt.GetPodUid(), PodName: attempt.GetPodName(),
				StartedAt: optionalTime(attempt.GetStartedAt()), FinishedAt: optionalTime(attempt.GetFinishedAt()),
				ExitCode: attempt.ExitCode, Reason: attempt.GetReason(),
			}); attemptErr != nil {
				return fmt.Errorf("save cron run attempt: %w", attemptErr)
			}
		}
		if run.before != run.after && cronRunFailed(run.after) {
			if eventErr := recordCronRunFailed(ctx, qtx, clusterID, placement, run, report); eventErr != nil {
				return eventErr
			}
		}
		if run.inserted {
			pruneErr := pruneCronRunHistory(
				ctx,
				qtx,
				s.config.CountLimits,
				placement.ResourceID,
				placement.EnvironmentID,
			)
			if pruneErr != nil {
				return pruneErr
			}
		}
		if run.carried && run.finished() {
			resource, getErr := qtx.GetResourceByID(ctx, placement.ResourceID)
			if getErr != nil {
				return fmt.Errorf("get cron job: %w", getErr)
			}
			renderErr := rerenderCronPlacements(ctx, qtx, resource, placement.EnvironmentID, s.config.ServiceDefaults)
			if renderErr != nil {
				return renderErr
			}
		}
		saved = cronRunOutcome(run.after)
		return recordRegionStatuses(ctx, qtx, placement.ResourceID, ClusterSilentAfter(s.heartbeatInterval))
	})
	if err != nil {
		return 0, fmt.Errorf("record cron run %s: %w", report.GetJobUid(), err)
	}
	return saved, nil
}

// recordCronMissed saves each scheduled time a placement reports missed as a missed run, and
// records one cron.run.missed per reason for the times seen for the first time.
func (s *AgentServer) recordCronMissed(
	ctx context.Context,
	clusterID uuid.UUID,
	generation int64,
	report *agentv1.CronMissedReport,
) error {
	ctx = agentReports(ctx, clusterID)
	params := genDb.InsertMissedCronRunsParams{ClusterID: clusterID}
	for _, tick := range report.GetTicks() {
		params.ScheduledAts = append(params.ScheduledAts, tick.GetScheduledAt().AsTime())
		params.Reasons = append(params.Reasons, string(cronMissedReasonName(tick.GetReason())))
		params.BlockedByJobNames = append(params.BlockedByJobNames, tick.GetBlockedByJobName())
	}
	err := withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		placement, found, err := lockCronPlacement(ctx, qtx, clusterID, generation, report.GetPlacementId())
		if err != nil || !found {
			return err
		}
		params.ResourceID, params.EnvironmentID, params.Region =
			placement.ResourceID, placement.EnvironmentID, placement.Region
		if params.Keep, err = cronRunHistory(ctx, qtx, s.config.CountLimits, placement.ResourceID); err != nil {
			return err
		}
		inserted, err := qtx.InsertMissedCronRuns(ctx, params)
		if err != nil {
			return fmt.Errorf("save missed runs: %w", err)
		}
		if len(inserted) == 0 {
			return nil
		}
		if err = recordCronRunsMissed(ctx, qtx, clusterID, placement, inserted); err != nil {
			return err
		}
		return pruneCronRunHistory(ctx, qtx, s.config.CountLimits, placement.ResourceID, placement.EnvironmentID)
	})
	if err != nil {
		return fmt.Errorf("record missed runs of placement %s: %w", report.GetPlacementId(), err)
	}
	return nil
}

// recordCronRunsMissed records one cron.run.missed per reason, spanning that reason's new missed runs.
func recordCronRunsMissed(
	ctx context.Context,
	qtx *genDb.Queries,
	clusterID uuid.UUID,
	placement genDb.GetCronPlacementRow,
	inserted []genDb.InsertMissedCronRunsRow,
) error {
	slices.SortFunc(
		inserted,
		func(a, b genDb.InsertMissedCronRunsRow) int { return a.ScheduledAt.Compare(b.ScheduledAt) },
	)
	byReason := map[genDb.CronMissedReason][]time.Time{}
	for _, row := range inserted {
		byReason[*row.MissedReason] = append(byReason[*row.MissedReason], row.ScheduledAt)
	}
	for _, reason := range slices.Sorted(maps.Keys(byReason)) {
		times := byReason[reason]
		if err := events.Observe(ctx, qtx, events.Observation{
			Type:          events.CronRunMissed,
			Producer:      &events.Producer{Type: genDb.ProducerTypeAgent, ID: &clusterID},
			ResourceID:    &placement.ResourceID,
			EnvironmentID: &placement.EnvironmentID,
			SubjectType:   events.SubjectResource,
			SubjectID:     &placement.ResourceID,
			Reason:        string(reason),
			OccurredAt:    times[0],
			Data: map[string]any{
				events.FieldRegion: placement.Region,
				events.FieldFrom:   times[0].Format(time.RFC3339),
				events.FieldTo:     times[len(times)-1].Format(time.RFC3339),
				events.FieldCount:  len(times),
			},
		}); err != nil {
			return err
		}
	}
	return nil
}

// lockCronPlacement locks the cron placement a report names and reports whether it exists; a
// placement that is gone or not a cron job's is not found. A report from a stream the cluster
// has since replaced fails, so it is never acknowledged.
func lockCronPlacement(
	ctx context.Context,
	qtx *genDb.Queries,
	clusterID uuid.UUID,
	generation int64,
	rawPlacementID string,
) (genDb.GetCronPlacementRow, bool, error) {
	placement, err := qtx.GetCronPlacement(ctx, genDb.GetCronPlacementParams{
		ID: uuid.MustParse(rawPlacementID), ClusterID: clusterID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.GetCronPlacementRow{}, false, nil
	}
	if err != nil {
		return genDb.GetCronPlacementRow{}, false, fmt.Errorf("lock cron placement: %w", err)
	}
	current, err := qtx.LockClusterSyncGeneration(ctx, clusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.GetCronPlacementRow{}, false, rpcerr.New(connect.CodePermissionDenied, ErrClusterRemoved)
	}
	if err != nil {
		return genDb.GetCronPlacementRow{}, false, fmt.Errorf("lock sync generation: %w", err)
	}
	if current != generation {
		return genDb.GetCronPlacementRow{}, false, rpcerr.New(connect.CodeAborted, errSyncSuperseded)
	}
	return placement, placement.ResourceType == genDb.ResourceTypeCron, nil
}

// savedCronRun is a run row a report moved: its outcome before and after, whether the report
// created it, and whether its placement carries it down as a Run now request or a cancel. A zero
// id means the report named a run that is gone.
type savedCronRun struct {
	id       uuid.UUID
	before   genDb.CronRunOutcome
	after    genDb.CronRunOutcome
	inserted bool
	carried  bool
}

// finished reports whether the report moved the run to a terminal outcome.
func (r savedCronRun) finished() bool {
	return r.before != r.after && cronOutcomeTerminal(r.after)
}

func cronOutcomeTerminal(outcome genDb.CronRunOutcome) bool {
	return outcome != genDb.CronRunOutcomePending && outcome != genDb.CronRunOutcomeRunning
}

func saveCronRun(
	ctx context.Context,
	qtx *genDb.Queries,
	placement genDb.GetCronPlacementRow,
	report *agentv1.CronRunReport,
) (savedCronRun, error) {
	outcome := cronRunOutcomeName(report.GetOutcome())
	var finishedAt *time.Time
	if outcome != genDb.CronRunOutcomeRunning {
		finishedAt = optionalTime(report.GetFinishedAt())
	}
	deploymentID := uuid.MustParse(report.GetDeploymentId())
	if report.GetRunId() == "" {
		row, err := qtx.UpsertScheduledCronRun(ctx, genDb.UpsertScheduledCronRunParams{
			ResourceID: placement.ResourceID, EnvironmentID: placement.EnvironmentID,
			ClusterID: placement.ClusterID, Region: placement.Region, DeploymentID: deploymentID,
			JobUid: report.GetJobUid(), JobName: report.GetJobName(),
			ScheduledAt: report.GetScheduledAt().AsTime(), StartedAt: optionalTime(report.GetStartedAt()),
			FinishedAt: finishedAt, Outcome: outcome, Message: report.GetMessage(),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return savedCronRun{}, nil
		}
		if err != nil {
			return savedCronRun{}, fmt.Errorf("save cron run: %w", err)
		}
		return savedCronRun{
			id: row.ID, before: row.Before, after: row.Outcome, inserted: row.Inserted, carried: row.CancelRequested,
		}, nil
	}
	runID := uuid.MustParse(report.GetRunId())
	locked, err := qtx.LockManualCronRun(ctx, genDb.LockManualCronRunParams{
		ID: runID, ResourceID: placement.ResourceID, ClusterID: placement.ClusterID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return savedCronRun{}, nil
	}
	if err != nil {
		return savedCronRun{}, fmt.Errorf("lock manual cron run: %w", err)
	}
	if locked.JobUid != nil && *locked.JobUid != report.GetJobUid() {
		slog.WarnContext(ctx, "dropping a cron run report whose Run now request another Job serves",
			"run_id", runID, "job_uid", report.GetJobUid(), "saved_job_uid", *locked.JobUid)
		return savedCronRun{}, nil
	}
	after, err := qtx.AdvanceManualCronRun(ctx, genDb.AdvanceManualCronRunParams{
		ID: runID, JobUid: report.GetJobUid(), JobName: report.GetJobName(), DeploymentID: deploymentID,
		StartedAt: optionalTime(report.GetStartedAt()), FinishedAt: finishedAt, Outcome: outcome,
		Message: report.GetMessage(),
	})
	if err != nil {
		return savedCronRun{}, fmt.Errorf("save manual cron run: %w", err)
	}
	return savedCronRun{id: runID, before: locked.Outcome, after: after, carried: true}, nil
}

func cronRunFailed(outcome genDb.CronRunOutcome) bool {
	return outcome == genDb.CronRunOutcomeFailed || outcome == genDb.CronRunOutcomeTimedOut
}

func recordCronRunFailed(
	ctx context.Context,
	qtx *genDb.Queries,
	clusterID uuid.UUID,
	placement genDb.GetCronPlacementRow,
	run savedCronRun,
	report *agentv1.CronRunReport,
) error {
	data := map[string]any{
		events.FieldRunID:       run.id.String(),
		events.FieldRegion:      placement.Region,
		events.FieldOutcome:     string(run.after),
		events.FieldScheduledAt: report.GetScheduledAt().AsTime().Format(time.RFC3339),
		events.FieldMessage:     report.GetMessage(),
	}
	observed := events.Observation{
		Type:          events.CronRunFailed,
		Producer:      &events.Producer{Type: genDb.ProducerTypeAgent, ID: &clusterID},
		ResourceID:    &placement.ResourceID,
		EnvironmentID: &placement.EnvironmentID,
		SubjectType:   events.SubjectCronRun,
		SubjectID:     &run.id,
		Reason:        string(run.after),
		Message:       report.GetMessage(),
		Data:          data,
	}
	if finished := report.GetFinishedAt(); finished != nil {
		observed.OccurredAt = finished.AsTime()
	}
	return events.Observe(ctx, qtx, observed)
}

// pruneCronRunHistory deletes a cron job's finished runs in the environment past its
// organization's cron_run_history.
func pruneCronRunHistory(
	ctx context.Context,
	qtx *genDb.Queries,
	defaults *configv1.CountLimits,
	resourceID, environmentID uuid.UUID,
) error {
	keep, err := cronRunHistory(ctx, qtx, defaults, resourceID)
	if err != nil {
		return err
	}
	pruned, err := qtx.PruneCronRunHistory(ctx, genDb.PruneCronRunHistoryParams{
		ResourceID: resourceID, EnvironmentID: environmentID, Keep: keep,
	})
	if err != nil {
		return fmt.Errorf("prune cron run history: %w", err)
	}
	if pruned == 0 {
		return nil
	}
	return audit.RecordSystem(ctx, qtx, audit.Action{
		Name:          audit.CronRunHistoryPruned,
		EnvironmentID: &environmentID,
		Target:        audit.Target{Type: events.SubjectResource, ID: &resourceID},
		Data:          map[string]any{events.FieldDeleted: pruned, events.FieldKeep: keep},
	})
}

// cronRunHistory is how many runs the resource's organization keeps per cron job and environment.
func cronRunHistory(
	ctx context.Context,
	qtx *genDb.Queries,
	defaults *configv1.CountLimits,
	resourceID uuid.UUID,
) (int32, error) {
	owner, err := qtx.GetWorkspaceOrganizationIDByResourceID(ctx, resourceID)
	if err != nil {
		return 0, fmt.Errorf("get cron job organization: %w", err)
	}
	counts, err := limits.ForOrg(ctx, qtx, defaults, owner.OrgID)
	if err != nil {
		return 0, err
	}
	return limits.CronRunHistory.Get(counts)
}

// The API enums of runs name the stored enums' values in upper case after these prefixes.
const (
	cronRunOutcomePrefix   = "CRON_RUN_OUTCOME_"
	cronMissedReasonPrefix = "CRON_MISSED_REASON_"
)

func cronRunOutcome(outcome genDb.CronRunOutcome) deploymentv1.CronRunOutcome {
	return deploymentv1.CronRunOutcome(
		deploymentv1.CronRunOutcome_value[cronRunOutcomePrefix+strings.ToUpper(string(outcome))],
	)
}

func cronRunOutcomeName(outcome deploymentv1.CronRunOutcome) genDb.CronRunOutcome {
	return genDb.CronRunOutcome(strings.ToLower(strings.TrimPrefix(outcome.String(), cronRunOutcomePrefix)))
}

func cronMissedReason(reason genDb.CronMissedReason) deploymentv1.CronMissedReason {
	return deploymentv1.CronMissedReason(
		deploymentv1.CronMissedReason_value[cronMissedReasonPrefix+strings.ToUpper(string(reason))],
	)
}

func cronMissedReasonName(reason deploymentv1.CronMissedReason) genDb.CronMissedReason {
	return genDb.CronMissedReason(strings.ToLower(strings.TrimPrefix(reason.String(), cronMissedReasonPrefix)))
}

func optionalTime(ts *timestamppb.Timestamp) *time.Time {
	if ts == nil {
		return nil
	}
	return new(ts.AsTime())
}
