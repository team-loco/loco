package service

import (
	"context"
	"fmt"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	// nextCronRunsHorizon is how far ahead CronActivity.next_runs lists every scheduled time.
	nextCronRunsHorizon = 24 * time.Hour
	// minNextCronRuns is how many scheduled times next_runs lists past the horizon.
	minNextCronRuns = 3
	// maxNextCronRuns bounds next_runs; a schedule at the 5-minute minimum has 288 times a day.
	maxNextCronRuns = 300
	// windowTotals is the bucket of a QueryCronRunBuckets row that summarizes the whole window.
	windowTotals = -1
)

// QueryCronActivity summarizes the runs and schedule of the cron jobs the caller can read in one environment.
func (s *ResourceServer) QueryCronActivity(
	ctx context.Context,
	req *resourcev1.QueryCronActivityRequest,
) (*resourcev1.QueryCronActivityResponse, error) {
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	resourceIDs, err := parseIDs("resource_ids", req.GetResourceIds())
	if err != nil {
		return nil, err
	}
	if err = req.GetStartTime().CheckValid(); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "invalid start_time").WithCause(err)
	}
	if err = req.GetEndTime().CheckValid(); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "invalid end_time").WithCause(err)
	}
	environmentID := uuid.MustParse(req.GetEnvironmentId())
	readable := s.authz.ReadableEntities(p.Scopes)
	jobs, err := s.queries.ListCronActivityJobs(ctx, genDb.ListCronActivityJobsParams{
		EnvironmentID: environmentID, FilterResourceIds: resourceIDs, SystemRead: readable.System,
		OrganizationIds: readable.Organizations, WorkspaceIds: readable.Workspaces, ResourceIds: readable.Resources,
	})
	if err != nil {
		return nil, fmt.Errorf("list cron jobs: %w", err)
	}
	visible := make([]uuid.UUID, 0, len(jobs))
	for _, job := range jobs {
		visible = append(visible, job.ResourceID)
	}
	buckets, err := s.queries.QueryCronRunBuckets(ctx, genDb.QueryCronRunBucketsParams{
		ResourceIds: visible, EnvironmentID: environmentID, Region: req.GetRegion(),
		Since: req.GetStartTime().AsTime(), Until: req.GetEndTime().AsTime(), BucketCount: req.GetBucketCount(),
	})
	if err != nil {
		return nil, fmt.Errorf("query cron run buckets: %w", err)
	}
	latest, err := s.queries.ListLatestFinishedCronRuns(ctx, genDb.ListLatestFinishedCronRunsParams{
		ResourceIds: visible, EnvironmentID: environmentID, Region: req.GetRegion(),
	})
	if err != nil {
		return nil, fmt.Errorf("list last finished cron runs: %w", err)
	}
	runs, err := s.activityRuns(ctx, buckets, latest)
	if err != nil {
		return nil, err
	}
	activity := make(map[uuid.UUID]*resourcev1.CronActivity, len(jobs))
	crons := make([]*resourcev1.CronActivity, 0, len(jobs))
	now := time.Now()
	for _, job := range jobs {
		cron, jobErr := cronActivityOf(job, now)
		if jobErr != nil {
			return nil, jobErr
		}
		activity[job.ResourceID] = cron
		crons = append(crons, cron)
	}
	for _, row := range buckets {
		cron := activity[row.ResourceID]
		counts := cronRunCounts(row)
		if row.Bucket == windowTotals {
			cron.Stats = &deploymentv1.CronRunStats{
				Counts:         counts,
				MedianDuration: secondsDuration(row.MedianSeconds),
				LongestRun:     runs[row.LongestFinishedID],
			}
			if finished := counts.GetSucceeded() + counts.GetFailed() + counts.GetTimedOut(); finished > 0 {
				cron.Stats.SuccessRate = new(float64(counts.GetSucceeded()) / float64(finished))
			}
			continue
		}
		cron.Buckets = append(cron.Buckets, &deploymentv1.CronRunBucket{
			Index: row.Bucket, Counts: counts, LongestDuration: secondsDuration(row.LongestSeconds),
			WorstRun: runs[row.WorstID],
		})
	}
	for _, row := range latest {
		activity[row.ResourceID].LastFinishedRun = runs[row.ID]
	}
	return &resourcev1.QueryCronActivityResponse{Crons: crons}, nil
}

// activityRuns converts the runs the buckets name and the last finished runs, by ID.
func (s *ResourceServer) activityRuns(
	ctx context.Context,
	buckets []genDb.QueryCronRunBucketsRow,
	latest []genDb.CronRun,
) (map[uuid.UUID]*deploymentv1.CronRun, error) {
	ids := make([]uuid.UUID, 0, len(buckets))
	for _, row := range buckets {
		ids = append(ids, row.WorstID)
		if row.LongestFinishedID != uuid.Nil {
			ids = append(ids, row.LongestFinishedID)
		}
	}
	rows, err := s.queries.ListCronRunsByID(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list bucket cron runs: %w", err)
	}
	protos, err := cronRunsProto(ctx, s.queries, append(rows, latest...), false)
	if err != nil {
		return nil, err
	}
	runs := make(map[uuid.UUID]*deploymentv1.CronRun, len(protos))
	for _, run := range protos {
		runs[uuid.MustParse(run.GetId())] = run
	}
	return runs, nil
}

// cronActivityOf is a cron job's next scheduled times and pause, with empty statistics.
func cronActivityOf(job genDb.ListCronActivityJobsRow, now time.Time) (*resourcev1.CronActivity, error) {
	spec, err := converter.DeserializeResourceSpec(job.Spec, genDb.ResourceTypeCron)
	if err != nil {
		return nil, fmt.Errorf("decode cron configuration of %s: %w", job.ResourceID, err)
	}
	cron := &resourcev1.CronActivity{
		ResourceId: job.ResourceID.String(),
		Stats: &deploymentv1.CronRunStats{
			Counts:         &deploymentv1.CronRunCounts{},
			MedianDuration: &durationpb.Duration{},
		},
	}
	if spec.GetCron().GetPaused() {
		cron.Pause = &resourcev1.CronPause{}
		if job.PausedAt != nil {
			cron.Pause.PausedAt = timestamppb.New(*job.PausedAt)
		}
		if job.PausedBy != nil {
			if cron.Pause.PausedBy, err = principalSnapshot(job.PausedBy); err != nil {
				return nil, err
			}
		}
		return cron, nil
	}
	if !job.Placed {
		return cron, nil
	}
	times, err := nextCronRuns(spec.GetCron(), now)
	if err != nil {
		return nil, fmt.Errorf("next runs of %s: %w", job.ResourceID, err)
	}
	for _, at := range times {
		cron.NextRuns = append(cron.NextRuns, timestamppb.New(at))
	}
	return cron, nil
}

// nextCronRuns is every scheduled time of a running cron job in the horizon after now, and at
// least the first minNextCronRuns, at most maxNextCronRuns, read in the job's time zone.
func nextCronRuns(spec *resourcev1.CronSpec, now time.Time) ([]time.Time, error) {
	if spec.GetPaused() {
		return nil, nil
	}
	schedule, err := locov1alpha1.ParseCronSchedule(spec.GetSchedule(), spec.GetTimeZone())
	if err != nil {
		return nil, err
	}
	horizon := now.Add(nextCronRunsHorizon)
	var times []time.Time
	for at := schedule.Next(now); !at.IsZero() && len(times) < maxNextCronRuns; at = schedule.Next(at) {
		pastHorizon := at.After(horizon)
		if pastHorizon && len(times) >= minNextCronRuns {
			break
		}
		times = append(times, at)
	}
	return times, nil
}

func cronRunCounts(row genDb.QueryCronRunBucketsRow) *deploymentv1.CronRunCounts {
	return &deploymentv1.CronRunCounts{
		Succeeded: row.Succeeded, Retried: row.Retried, Failed: row.Failed, TimedOut: row.TimedOut,
		Canceled: row.Canceled, Missed: row.Missed, Active: row.Active,
	}
}

func secondsDuration(seconds float64) *durationpb.Duration {
	return durationpb.New(time.Duration(seconds * float64(time.Second)))
}
