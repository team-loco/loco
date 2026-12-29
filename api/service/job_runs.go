package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

var (
	errJobRunNotFound = rpcerr.NewCoded(connect.CodeNotFound, "job run not found")
	errNotJob         = rpcerr.NewCoded(connect.CodeInvalidArgument, "the resource is not a job")
)

// ListJobRuns lists a job's runs in one environment, newest scheduled first.
func (s *ResourceServer) ListJobRuns(
	ctx context.Context,
	req *resourcev1.ListJobRunsRequest,
) (*resourcev1.ListJobRunsResponse, error) {
	res, env, err := s.visibleJobEnvironment(ctx, req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	cursor, err := decodePositionCursor(req.GetPageToken())
	if err != nil {
		return nil, rpcerr.New(connect.CodeInvalidArgument, err)
	}
	outcomes := make([]string, 0, len(req.GetOutcomes()))
	for _, outcome := range req.GetOutcomes() {
		outcomes = append(outcomes, string(jobRunOutcomeName(outcome)))
	}
	pageSize := normalizePageSize(req.GetPageSize())
	params := genDb.ListJobRunsParams{
		ResourceID: res.ID, EnvironmentID: env.ID, Region: req.GetRegion(), Outcomes: outcomes,
		PageScheduledAt: cursor.CreatedAt, RowLimit: pageSize + 1,
	}
	if cursor.ID != nil {
		params.PageID = new(uuid.MustParse(*cursor.ID))
	}
	rows, err := s.queries.ListJobRuns(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("list job runs: %w", err)
	}
	rows, next := trimPage(rows, pageSize, func(run genDb.JobRun) (uuid.UUID, time.Time) {
		return run.ID, run.ScheduledAt
	})
	runs, err := jobRunsProto(ctx, s.queries, rows, false)
	if err != nil {
		return nil, err
	}
	return &resourcev1.ListJobRunsResponse{Runs: runs, NextPageToken: next}, nil
}

// GetJobRun returns one run with its attempts.
func (s *ResourceServer) GetJobRun(
	ctx context.Context,
	req *resourcev1.GetJobRunRequest,
) (*resourcev1.GetJobRunResponse, error) {
	row, err := s.queries.GetJobRun(ctx, uuid.MustParse(req.GetRunId()))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errJobRunNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get job run: %w", err)
	}
	required := actions.New(actions.ReadJobRuns, row.ResourceID)
	if authErr := authorizeVisible(ctx, s.authz, required, errJobRunNotFound); authErr != nil {
		return nil, authErr
	}
	runs, err := jobRunsProto(ctx, s.queries, []genDb.JobRun{row}, true)
	if err != nil {
		return nil, err
	}
	return &resourcev1.GetJobRunResponse{Run: runs[0]}, nil
}

// visibleJobEnvironment reads a job the caller can read and one environment of its workspace.
func (s *ResourceServer) visibleJobEnvironment(
	ctx context.Context,
	rawResourceID, rawEnvironmentID string,
) (genDb.Resource, genDb.Environment, error) {
	resourceID := uuid.MustParse(rawResourceID)
	required := actions.New(actions.ReadJobRuns, resourceID)
	if err := authorizeVisible(ctx, s.authz, required, ErrResourceNotFound); err != nil {
		return genDb.Resource{}, genDb.Environment{}, err
	}
	return s.jobEnvironment(ctx, resourceID, rawEnvironmentID)
}

// jobEnvironment reads a job and one environment of its workspace.
func (s *ResourceServer) jobEnvironment(
	ctx context.Context,
	resourceID uuid.UUID,
	rawEnvironmentID string,
) (genDb.Resource, genDb.Environment, error) {
	res, err := s.queries.GetResourceByID(ctx, resourceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.Resource{}, genDb.Environment{}, ErrResourceNotFound
	}
	if err != nil {
		return genDb.Resource{}, genDb.Environment{}, fmt.Errorf("get resource: %w", err)
	}
	if res.Type != genDb.ResourceTypeJob {
		return genDb.Resource{}, genDb.Environment{}, errNotJob
	}
	env, err := s.queries.GetEnvironmentByID(ctx, uuid.MustParse(rawEnvironmentID))
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.Resource{}, genDb.Environment{}, ErrEnvironmentNotFound
	}
	if err != nil {
		return genDb.Resource{}, genDb.Environment{}, fmt.Errorf("get environment: %w", err)
	}
	if env.WorkspaceID != res.WorkspaceID {
		return genDb.Resource{}, genDb.Environment{}, ErrEnvironmentNotFound
	}
	return res, env, nil
}

// jobRunsProto converts runs with the principals that requested them, their attempt counts and
// newest exit codes, and, when withAttempts is set, their attempts.
func jobRunsProto(
	ctx context.Context,
	q genDb.Querier,
	rows []genDb.JobRun,
	withAttempts bool,
) ([]*deploymentv1.JobRun, error) {
	ids := make([]uuid.UUID, 0, len(rows))
	auditIDs := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
		if row.RequestedByAuditID != nil {
			auditIDs = append(auditIDs, *row.RequestedByAuditID)
		}
	}
	principals, err := q.ListAuditPrincipals(ctx, auditIDs)
	if err != nil {
		return nil, fmt.Errorf("list job run principals: %w", err)
	}
	snapshots := make(map[uuid.UUID]*auditv1.PrincipalSnapshot, len(principals))
	for _, p := range principals {
		if snapshots[p.ID], err = principalSnapshot(p.Principal); err != nil {
			return nil, err
		}
	}
	attempts, err := q.ListJobRunAttempts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list job run attempts: %w", err)
	}
	resourceIDs := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		resourceIDs = append(resourceIDs, row.ResourceID)
	}
	resources, err := q.ListResourcesByIDs(ctx, resourceIDs)
	if err != nil {
		return nil, fmt.Errorf("list job run resources: %w", err)
	}
	names := make(map[uuid.UUID]string, len(resources))
	for _, resource := range resources {
		names[resource.ID] = resource.Name
	}
	byRun := make(map[uuid.UUID][]genDb.JobRunAttempt, len(rows))
	for _, attempt := range attempts {
		byRun[attempt.RunID] = append(byRun[attempt.RunID], attempt)
	}
	runs := make([]*deploymentv1.JobRun, 0, len(rows))
	for _, row := range rows {
		run := jobRunProto(row, byRun[row.ID], withAttempts)
		run.ResourceName = names[row.ResourceID]
		if row.RequestedByAuditID != nil {
			run.RequestedBy = snapshots[*row.RequestedByAuditID]
		}
		runs = append(runs, run)
	}
	return runs, nil
}

func jobRunProto(row genDb.JobRun, attempts []genDb.JobRunAttempt, withAttempts bool) *deploymentv1.JobRun {
	run := &deploymentv1.JobRun{
		Id:            row.ID.String(),
		ResourceId:    row.ResourceID.String(),
		EnvironmentId: row.EnvironmentID.String(),
		Region:        row.Region,
		Trigger:       jobRunTriggers[row.Trigger],
		ScheduledAt:   timestamppb.New(row.ScheduledAt),
		StartedAt:     optionalTimestamp(row.StartedAt),
		FinishedAt:    optionalTimestamp(row.FinishedAt),
		Outcome:       jobRunOutcome(row.Outcome),
		Message:       row.Message,
		JobName:       row.JobName,
		AttemptCount:  int32(len(attempts)),
	}
	if row.DeploymentID != nil {
		run.DeploymentId = row.DeploymentID.String()
	}
	if row.MissedReason != nil {
		run.MissedReason = jobMissedReason(*row.MissedReason)
	}
	if row.BlockedByRunID != nil {
		run.BlockedByRunId = row.BlockedByRunID.String()
	}
	for _, attempt := range attempts {
		if attempt.ExitCode != nil {
			run.ExitCode = attempt.ExitCode
		}
		if withAttempts {
			run.Attempts = append(run.Attempts, &deploymentv1.JobRunAttempt{
				PodName:    attempt.PodName,
				StartedAt:  optionalTimestamp(attempt.StartedAt),
				FinishedAt: optionalTimestamp(attempt.FinishedAt),
				ExitCode:   attempt.ExitCode,
				Reason:     attempt.Reason,
			})
		}
	}
	return run
}

var jobRunTriggers = map[genDb.JobRunTrigger]deploymentv1.JobRunTrigger{
	genDb.JobRunTriggerSchedule: deploymentv1.JobRunTrigger_JOB_RUN_TRIGGER_SCHEDULE,
	genDb.JobRunTriggerManual:   deploymentv1.JobRunTrigger_JOB_RUN_TRIGGER_MANUAL,
}
