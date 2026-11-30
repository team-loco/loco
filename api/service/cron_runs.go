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
	errCronRunNotFound = rpcerr.NewCoded(connect.CodeNotFound, "cron run not found")
	errNotCron         = rpcerr.NewCoded(connect.CodeInvalidArgument, "the resource is not a cron job")
)

// ListCronRuns lists a cron job's runs in one environment, newest scheduled first.
func (s *ResourceServer) ListCronRuns(
	ctx context.Context,
	req *resourcev1.ListCronRunsRequest,
) (*resourcev1.ListCronRunsResponse, error) {
	res, env, err := s.visibleCronEnvironment(ctx, req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	cursor, err := decodePositionCursor(req.GetPageToken())
	if err != nil {
		return nil, rpcerr.New(connect.CodeInvalidArgument, err)
	}
	outcomes := make([]string, 0, len(req.GetOutcomes()))
	for _, outcome := range req.GetOutcomes() {
		outcomes = append(outcomes, string(cronRunOutcomeName(outcome)))
	}
	pageSize := normalizePageSize(req.GetPageSize())
	params := genDb.ListCronRunsParams{
		ResourceID: res.ID, EnvironmentID: env.ID, Region: req.GetRegion(), Outcomes: outcomes,
		PageScheduledAt: cursor.CreatedAt, RowLimit: pageSize + 1,
	}
	if cursor.ID != nil {
		params.PageID = new(uuid.MustParse(*cursor.ID))
	}
	rows, err := s.queries.ListCronRuns(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("list cron runs: %w", err)
	}
	rows, next := trimPage(rows, pageSize, func(run genDb.CronRun) (uuid.UUID, time.Time) {
		return run.ID, run.ScheduledAt
	})
	runs, err := cronRunsProto(ctx, s.queries, rows, false)
	if err != nil {
		return nil, err
	}
	return &resourcev1.ListCronRunsResponse{Runs: runs, NextPageToken: next}, nil
}

// GetCronRun returns one run with its attempts.
func (s *ResourceServer) GetCronRun(
	ctx context.Context,
	req *resourcev1.GetCronRunRequest,
) (*resourcev1.GetCronRunResponse, error) {
	row, err := s.queries.GetCronRun(ctx, uuid.MustParse(req.GetRunId()))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errCronRunNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get cron run: %w", err)
	}
	required := actions.New(actions.ReadCronRuns, row.ResourceID)
	if authErr := authorizeVisible(ctx, s.authz, required, errCronRunNotFound); authErr != nil {
		return nil, authErr
	}
	runs, err := cronRunsProto(ctx, s.queries, []genDb.CronRun{row}, true)
	if err != nil {
		return nil, err
	}
	return &resourcev1.GetCronRunResponse{Run: runs[0]}, nil
}

// ListCronMissedTicks lists a cron job's missed ranges in one environment, newest first.
func (s *ResourceServer) ListCronMissedTicks(
	ctx context.Context,
	req *resourcev1.ListCronMissedTicksRequest,
) (*resourcev1.ListCronMissedTicksResponse, error) {
	res, env, err := s.visibleCronEnvironment(ctx, req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	cursor, err := decodePositionCursor(req.GetPageToken())
	if err != nil {
		return nil, rpcerr.New(connect.CodeInvalidArgument, err)
	}
	pageSize := normalizePageSize(req.GetPageSize())
	params := genDb.ListCronMissedTicksParams{
		ResourceID: res.ID, EnvironmentID: env.ID, PageToAt: cursor.CreatedAt, RowLimit: pageSize + 1,
	}
	if cursor.ID != nil {
		params.PageID = new(uuid.MustParse(*cursor.ID))
	}
	rows, err := s.queries.ListCronMissedTicks(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("list missed ticks: %w", err)
	}
	rows, next := trimPage(rows, pageSize, func(tick genDb.CronMissedTick) (uuid.UUID, time.Time) {
		return tick.ID, tick.ToAt
	})
	missed := make([]*deploymentv1.CronMissedTicks, 0, len(rows))
	for _, row := range rows {
		missed = append(missed, &deploymentv1.CronMissedTicks{
			Region: row.Region,
			From:   timestamppb.New(row.FromAt),
			To:     timestamppb.New(row.ToAt),
			Count:  row.TickCount,
			Reason: cronMissedReason(row.Reason),
		})
	}
	return &resourcev1.ListCronMissedTicksResponse{Missed: missed, NextPageToken: next}, nil
}

// visibleCronEnvironment reads a cron job the caller can read and one environment of its workspace.
func (s *ResourceServer) visibleCronEnvironment(
	ctx context.Context,
	rawResourceID, rawEnvironmentID string,
) (genDb.Resource, genDb.Environment, error) {
	resourceID := uuid.MustParse(rawResourceID)
	required := actions.New(actions.ReadCronRuns, resourceID)
	if err := authorizeVisible(ctx, s.authz, required, ErrResourceNotFound); err != nil {
		return genDb.Resource{}, genDb.Environment{}, err
	}
	return s.cronEnvironment(ctx, resourceID, rawEnvironmentID)
}

// cronEnvironment reads a cron job and one environment of its workspace.
func (s *ResourceServer) cronEnvironment(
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
	if res.Type != genDb.ResourceTypeCron {
		return genDb.Resource{}, genDb.Environment{}, errNotCron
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

// cronRunsProto converts runs with the principals that requested them, their attempt counts and
// newest exit codes, and, when withAttempts is set, their attempts.
func cronRunsProto(
	ctx context.Context,
	q genDb.Querier,
	rows []genDb.CronRun,
	withAttempts bool,
) ([]*deploymentv1.CronRun, error) {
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
		return nil, fmt.Errorf("list cron run principals: %w", err)
	}
	snapshots := make(map[uuid.UUID]*auditv1.PrincipalSnapshot, len(principals))
	for _, p := range principals {
		if snapshots[p.ID], err = principalSnapshot(p.Principal); err != nil {
			return nil, err
		}
	}
	attempts, err := q.ListCronRunAttempts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list cron run attempts: %w", err)
	}
	byRun := make(map[uuid.UUID][]genDb.CronRunAttempt, len(rows))
	for _, attempt := range attempts {
		byRun[attempt.RunID] = append(byRun[attempt.RunID], attempt)
	}
	runs := make([]*deploymentv1.CronRun, 0, len(rows))
	for _, row := range rows {
		run := cronRunProto(row, byRun[row.ID], withAttempts)
		if row.RequestedByAuditID != nil {
			run.RequestedBy = snapshots[*row.RequestedByAuditID]
		}
		runs = append(runs, run)
	}
	return runs, nil
}

func cronRunProto(row genDb.CronRun, attempts []genDb.CronRunAttempt, withAttempts bool) *deploymentv1.CronRun {
	run := &deploymentv1.CronRun{
		Id:            row.ID.String(),
		ResourceId:    row.ResourceID.String(),
		EnvironmentId: row.EnvironmentID.String(),
		Region:        row.Region,
		Trigger:       cronRunTriggers[row.Trigger],
		ScheduledAt:   timestamppb.New(row.ScheduledAt),
		StartedAt:     optionalTimestamp(row.StartedAt),
		FinishedAt:    optionalTimestamp(row.FinishedAt),
		Outcome:       cronRunOutcome(row.Outcome),
		Message:       row.Message,
		JobName:       row.JobName,
		AttemptCount:  int32(len(attempts)),
	}
	if row.DeploymentID != nil {
		run.DeploymentId = row.DeploymentID.String()
	}
	for _, attempt := range attempts {
		if attempt.ExitCode != nil {
			run.ExitCode = attempt.ExitCode
		}
		if withAttempts {
			run.Attempts = append(run.Attempts, &deploymentv1.CronRunAttempt{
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

var cronRunTriggers = map[genDb.CronRunTrigger]deploymentv1.CronRunTrigger{
	genDb.CronRunTriggerSchedule: deploymentv1.CronRunTrigger_CRON_RUN_TRIGGER_SCHEDULE,
	genDb.CronRunTriggerManual:   deploymentv1.CronRunTrigger_CRON_RUN_TRIGGER_MANUAL,
}
