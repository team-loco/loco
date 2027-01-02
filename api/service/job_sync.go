package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"buf.build/go/protovalidate"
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
)

// applyJobRun records a run report and acknowledges it once the commit holds.
func (ss *syncSession) applyJobRun(ctx context.Context, report *agentv1.JobRunReport) (settleFunc, error) {
	if err := protovalidate.Validate(report); err != nil {
		slog.WarnContext(ctx, "ignoring an invalid job run report", "cluster_id", ss.clusterID, "error", err)
		return nil, nil
	}
	outcome, err := ss.server.recordJobRun(ctx, ss.clusterID, ss.generation, report)
	if err != nil {
		return nil, err
	}
	ack := &agentv1.SyncResponse{Message: &agentv1.SyncResponse_JobRunAck{JobRunAck: &agentv1.JobRunAck{
		JobUid: report.GetJobUid(), Outcome: outcome,
	}}}
	return func(context.Context) error { return ss.sendFn(ack) }, nil
}

// applyJobMissed records missed ticks and acknowledges them once the commit holds.
func (ss *syncSession) applyJobMissed(ctx context.Context, report *agentv1.JobMissedReport) (settleFunc, error) {
	if err := protovalidate.Validate(report); err != nil {
		slog.WarnContext(ctx, "ignoring an invalid job missed report", "cluster_id", ss.clusterID, "error", err)
		return nil, nil
	}
	if job := ss.unsavedBlocker(report); job != "" {
		return nil, fmt.Errorf("job run %s, which blocked a missed tick, is not saved yet", job)
	}
	if err := ss.server.recordJobMissed(ctx, ss.clusterID, ss.generation, report); err != nil {
		return nil, err
	}
	ack := &agentv1.SyncResponse{Message: &agentv1.SyncResponse_JobMissedAck{JobMissedAck: &agentv1.JobMissedAck{
		PlacementId: report.GetPlacementId(), Ticks: report.GetTicks(),
		PlacementNamespace: report.GetPlacementNamespace(), PlacementName: report.GetPlacementName(),
	}}}
	return func(context.Context) error { return ss.sendFn(ack) }, nil
}

// unsavedBlocker returns the Job of an unsaved run that blocked one of the report's ticks, or nothing. A missed
// tick links to the run that blocked it only when that run is saved first.
func (ss *syncSession) unsavedBlocker(report *agentv1.JobMissedReport) string {
	for _, msg := range ss.unsaved {
		run := msg.GetJobRun()
		if run == nil || run.GetPlacementId() != report.GetPlacementId() {
			continue
		}
		for _, tick := range report.GetTicks() {
			if tick.GetBlockedByJobName() == run.GetJobName() {
				return run.GetJobName()
			}
		}
	}
	return ""
}

// recordJobHeldDeployments records the deployments the inventory's job placements still run Jobs of.
func (ss *syncSession) recordJobHeldDeployments(
	ctx context.Context,
	qtx *genDb.Queries,
	observed map[uuid.UUID]*agentv1.InventoryEntry,
) error {
	held := map[string][]string{}
	for id, entry := range observed {
		for _, raw := range entry.GetJobDeploymentIds() {
			deploymentID, err := uuid.Parse(raw)
			if err != nil {
				slog.WarnContext(ctx, "ignoring a held job deployment with an invalid id",
					"cluster_id", ss.clusterID, "placement_id", id, "deployment_id", fmt.Sprintf("%.64s", raw))
				continue
			}
			held[id.String()] = append(held[id.String()], deploymentID.String())
		}
	}
	encoded, err := json.Marshal(held)
	if err != nil {
		return fmt.Errorf("encode held job deployments: %w", err)
	}
	if err := qtx.SetJobHeldDeployments(ctx, genDb.SetJobHeldDeploymentsParams{
		ClusterID: ss.clusterID, Held: encoded,
	}); err != nil {
		return fmt.Errorf("record held job deployments: %w", err)
	}
	return nil
}

// recordJobRun saves a run report and returns the outcome the run holds after the commit. A
// report whose placement, environment, resource or manual run is gone is dropped and answered as canceled.
func (s *AgentServer) recordJobRun(
	ctx context.Context,
	clusterID uuid.UUID,
	generation int64,
	report *agentv1.JobRunReport,
) (deploymentv1.JobRunOutcome, error) {
	ctx = agentReports(ctx, clusterID)
	discarded := deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_CANCELED
	saved := discarded
	err := inTx(ctx, s.db, func(tx pgx.Tx) error {
		qtx := genDb.New(tx)
		placement, found, err := lockJobPlacement(ctx, qtx, clusterID, generation, report.GetPlacementId())
		if err != nil || !found {
			return err
		}
		run, err := saveJobRun(ctx, qtx, placement, report)
		if err != nil || run.id == uuid.Nil {
			return err
		}
		for _, attempt := range report.GetAttempts() {
			if attemptErr := qtx.UpsertJobRunAttempt(ctx, genDb.UpsertJobRunAttemptParams{
				RunID: run.id, PodUid: attempt.GetPodUid(), PodName: attempt.GetPodName(),
				StartedAt: optionalTime(attempt.GetStartedAt()), FinishedAt: optionalTime(attempt.GetFinishedAt()),
				ExitCode: attempt.ExitCode, Reason: attempt.GetReason(),
			}); attemptErr != nil {
				return fmt.Errorf("save job run attempt: %w", attemptErr)
			}
		}
		if run.before != run.after && jobRunFailed(run.after) {
			if eventErr := recordJobRunFailed(ctx, qtx, clusterID, placement, run, report); eventErr != nil {
				return eventErr
			}
		}
		if run.inserted {
			pruneErr := pruneJobRunHistory(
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
				return fmt.Errorf("get job: %w", getErr)
			}
			renderErr := rerenderJobPlacements(ctx, qtx, resource, placement.EnvironmentID, s.config.ServiceDefaults)
			if renderErr != nil {
				return renderErr
			}
		}
		saved = jobRunOutcome(run.after)
		return recordRegionStatuses(ctx, tx, placement.ResourceID, ClusterSilentAfter(s.heartbeatInterval))
	})
	if err != nil {
		return 0, fmt.Errorf("record job run %s: %w", report.GetJobUid(), err)
	}
	return saved, nil
}

// recordJobMissed saves each scheduled time a placement reports missed as a missed run, and
// records one job.run.missed per reason spanning the times seen for the first time.
func (s *AgentServer) recordJobMissed(
	ctx context.Context,
	clusterID uuid.UUID,
	generation int64,
	report *agentv1.JobMissedReport,
) error {
	ctx = agentReports(ctx, clusterID)
	params := genDb.InsertMissedJobRunsParams{ClusterID: clusterID}
	for _, tick := range report.GetTicks() {
		params.ScheduledAts = append(params.ScheduledAts, tick.GetScheduledAt().AsTime())
		params.Reasons = append(params.Reasons, string(jobMissedReasonName(tick.GetReason())))
		params.BlockedByJobNames = append(params.BlockedByJobNames, tick.GetBlockedByJobName())
	}
	err := withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		placement, found, err := lockJobPlacement(ctx, qtx, clusterID, generation, report.GetPlacementId())
		if err != nil || !found {
			return err
		}
		params.ResourceID, params.EnvironmentID, params.Region =
			placement.ResourceID, placement.EnvironmentID, placement.Region
		if params.Keep, err = jobRunHistory(ctx, qtx, s.config.CountLimits, placement.ResourceID); err != nil {
			return err
		}
		inserted, err := qtx.InsertMissedJobRuns(ctx, params)
		if err != nil {
			return fmt.Errorf("save missed runs: %w", err)
		}
		if len(inserted) == 0 {
			return nil
		}
		for _, missed := range inserted {
			if err = events.Observe(ctx, qtx, events.Observation{
				Type:          events.JobRunMissed,
				Producer:      &events.Producer{Type: genDb.ProducerTypeAgent, ID: &clusterID},
				ResourceID:    &placement.ResourceID,
				EnvironmentID: &placement.EnvironmentID,
				SubjectType:   events.SubjectResource,
				SubjectID:     &placement.ResourceID,
				Reason:        string(missed.Reason),
				OccurredAt:    missed.FirstAt,
				Data: map[string]any{
					events.FieldRegion: placement.Region,
					events.FieldFrom:   missed.FirstAt.Format(time.RFC3339),
					events.FieldTo:     missed.LastAt.Format(time.RFC3339),
					events.FieldCount:  missed.Missed,
				},
			}); err != nil {
				return err
			}
		}
		return pruneJobRunHistory(ctx, qtx, s.config.CountLimits, placement.ResourceID, placement.EnvironmentID)
	})
	if err != nil {
		return fmt.Errorf("record missed runs of placement %s: %w", report.GetPlacementId(), err)
	}
	return nil
}

// lockJobPlacement locks the job placement a report names and reports whether it exists; a placement
// that is gone, not a job's or of a deleted environment is not found. A report from a stream the cluster
// has since replaced fails, so it is never acknowledged.
func lockJobPlacement(
	ctx context.Context,
	qtx *genDb.Queries,
	clusterID uuid.UUID,
	generation int64,
	rawPlacementID string,
) (genDb.GetJobPlacementRow, bool, error) {
	placement, err := qtx.GetJobPlacement(ctx, genDb.GetJobPlacementParams{
		ID: uuid.MustParse(rawPlacementID), ClusterID: clusterID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.GetJobPlacementRow{}, false, nil
	}
	if err != nil {
		return genDb.GetJobPlacementRow{}, false, fmt.Errorf("lock job placement: %w", err)
	}
	if err = lockSyncGeneration(ctx, qtx, clusterID, generation); err != nil {
		return genDb.GetJobPlacementRow{}, false, err
	}
	// The resource's lock holds off the environment's deletion, so this read starts after that lock.
	_, err = qtx.GetEnvironmentByID(ctx, placement.EnvironmentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.GetJobPlacementRow{}, false, nil
	}
	if err != nil {
		return genDb.GetJobPlacementRow{}, false, fmt.Errorf("get the job's environment: %w", err)
	}
	return placement, placement.ResourceType == genDb.ResourceTypeJob, nil
}

// savedJobRun is a run row a report moved: its outcome before and after, whether the report
// created it, and whether its placement carries it down as a Run now request or a cancel. A zero
// id means the report named a run that is gone.
type savedJobRun struct {
	id       uuid.UUID
	before   genDb.JobRunOutcome
	after    genDb.JobRunOutcome
	inserted bool
	carried  bool
}

// finished reports whether the report moved the run to a terminal outcome.
func (r savedJobRun) finished() bool {
	return r.before != r.after && jobOutcomeTerminal(r.after)
}

func jobOutcomeTerminal(outcome genDb.JobRunOutcome) bool {
	return outcome != genDb.JobRunOutcomePending && outcome != genDb.JobRunOutcomeRunning
}

func saveJobRun(
	ctx context.Context,
	qtx *genDb.Queries,
	placement genDb.GetJobPlacementRow,
	report *agentv1.JobRunReport,
) (savedJobRun, error) {
	outcome := jobRunOutcomeName(report.GetOutcome())
	var finishedAt *time.Time
	if outcome != genDb.JobRunOutcomeRunning {
		finishedAt = optionalTime(report.GetFinishedAt())
	}
	deploymentID := uuid.MustParse(report.GetDeploymentId())
	runID := uuid.MustParse(report.GetRunId())
	if report.GetTrigger() == deploymentv1.JobRunTrigger_JOB_RUN_TRIGGER_SCHEDULE {
		row, err := qtx.UpsertScheduledJobRun(ctx, genDb.UpsertScheduledJobRunParams{
			ID: runID, ResourceID: placement.ResourceID, EnvironmentID: placement.EnvironmentID,
			ClusterID: placement.ClusterID, Region: placement.Region, DeploymentID: deploymentID,
			JobUid: report.GetJobUid(), JobName: report.GetJobName(),
			ScheduledAt: report.GetScheduledAt().AsTime(), StartedAt: optionalTime(report.GetStartedAt()),
			FinishedAt: finishedAt, Outcome: outcome, Message: report.GetMessage(),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return savedJobRun{}, nil
		}
		if err != nil {
			return savedJobRun{}, fmt.Errorf("save job run: %w", err)
		}
		return savedJobRun{
			id: row.ID, before: row.Before, after: row.Outcome, inserted: row.Inserted, carried: row.CancelRequested,
		}, nil
	}
	locked, err := qtx.LockManualJobRun(ctx, genDb.LockManualJobRunParams{
		ID: runID, ResourceID: placement.ResourceID, ClusterID: placement.ClusterID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return savedJobRun{}, nil
	}
	if err != nil {
		return savedJobRun{}, fmt.Errorf("lock manual job run: %w", err)
	}
	if locked.JobUid != nil && *locked.JobUid != report.GetJobUid() {
		slog.WarnContext(ctx, "dropping a job run report whose Run now request another Job serves",
			"run_id", runID, "job_uid", report.GetJobUid(), "saved_job_uid", *locked.JobUid)
		return savedJobRun{}, nil
	}
	after, err := qtx.AdvanceManualJobRun(ctx, genDb.AdvanceManualJobRunParams{
		ID: runID, JobUid: report.GetJobUid(), JobName: report.GetJobName(), DeploymentID: deploymentID,
		StartedAt: optionalTime(report.GetStartedAt()), FinishedAt: finishedAt, Outcome: outcome,
		Message: report.GetMessage(),
	})
	if err != nil {
		return savedJobRun{}, fmt.Errorf("save manual job run: %w", err)
	}
	return savedJobRun{id: runID, before: locked.Outcome, after: after, carried: true}, nil
}

func jobRunFailed(outcome genDb.JobRunOutcome) bool {
	return outcome == genDb.JobRunOutcomeFailed || outcome == genDb.JobRunOutcomeTimedOut
}

func recordJobRunFailed(
	ctx context.Context,
	qtx *genDb.Queries,
	clusterID uuid.UUID,
	placement genDb.GetJobPlacementRow,
	run savedJobRun,
	report *agentv1.JobRunReport,
) error {
	data := map[string]any{
		events.FieldRunID:       run.id.String(),
		events.FieldRegion:      placement.Region,
		events.FieldOutcome:     string(run.after),
		events.FieldScheduledAt: report.GetScheduledAt().AsTime().Format(time.RFC3339),
		events.FieldMessage:     report.GetMessage(),
	}
	observed := events.Observation{
		Type:          events.JobRunFailed,
		Producer:      &events.Producer{Type: genDb.ProducerTypeAgent, ID: &clusterID},
		ResourceID:    &placement.ResourceID,
		EnvironmentID: &placement.EnvironmentID,
		SubjectType:   events.SubjectJobRun,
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

// pruneJobRunHistory deletes a job's finished runs in the environment past its
// organization's job_run_history.
func pruneJobRunHistory(
	ctx context.Context,
	qtx *genDb.Queries,
	defaults *configv1.CountLimits,
	resourceID, environmentID uuid.UUID,
) error {
	keep, err := jobRunHistory(ctx, qtx, defaults, resourceID)
	if err != nil {
		return err
	}
	pruned, err := qtx.PruneJobRunHistory(ctx, genDb.PruneJobRunHistoryParams{
		ResourceID: resourceID, EnvironmentID: environmentID, Keep: keep,
	})
	if err != nil {
		return fmt.Errorf("prune job run history: %w", err)
	}
	if pruned == 0 {
		return nil
	}
	return audit.RecordSystem(ctx, qtx, audit.Action{
		Name:          audit.JobRunHistoryPruned,
		EnvironmentID: &environmentID,
		Target:        audit.Target{Type: events.SubjectResource, ID: &resourceID},
		Data:          map[string]any{events.FieldDeleted: pruned, events.FieldKeep: keep},
	})
}

// jobRunHistory is how many runs the resource's organization keeps per job and environment.
func jobRunHistory(
	ctx context.Context,
	qtx *genDb.Queries,
	defaults *configv1.CountLimits,
	resourceID uuid.UUID,
) (int32, error) {
	owner, err := qtx.GetWorkspaceOrganizationIDByResourceID(ctx, resourceID)
	if err != nil {
		return 0, fmt.Errorf("get job organization: %w", err)
	}
	counts, err := limits.ForOrg(ctx, qtx, defaults, owner.OrgID)
	if err != nil {
		return 0, err
	}
	return limits.JobRunHistory.Get(counts)
}

// The API enums of runs name the stored enums' values in upper case after these prefixes.
const (
	jobRunOutcomePrefix   = "JOB_RUN_OUTCOME_"
	jobMissedReasonPrefix = "JOB_MISSED_REASON_"
)

func jobRunOutcome(outcome genDb.JobRunOutcome) deploymentv1.JobRunOutcome {
	return deploymentv1.JobRunOutcome(
		deploymentv1.JobRunOutcome_value[jobRunOutcomePrefix+strings.ToUpper(string(outcome))],
	)
}

func jobRunOutcomeName(outcome deploymentv1.JobRunOutcome) genDb.JobRunOutcome {
	return genDb.JobRunOutcome(strings.ToLower(strings.TrimPrefix(outcome.String(), jobRunOutcomePrefix)))
}

func jobMissedReason(reason genDb.JobMissedReason) deploymentv1.JobMissedReason {
	return deploymentv1.JobMissedReason(
		deploymentv1.JobMissedReason_value[jobMissedReasonPrefix+strings.ToUpper(string(reason))],
	)
}

func jobMissedReasonName(reason deploymentv1.JobMissedReason) genDb.JobMissedReason {
	return genDb.JobMissedReason(strings.ToLower(strings.TrimPrefix(reason.String(), jobMissedReasonPrefix)))
}

func optionalTime(ts *timestamppb.Timestamp) *time.Time {
	if ts == nil {
		return nil
	}
	return new(ts.AsTime())
}
