package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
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
		EnvironmentID:     environmentID,
		FilterResourceIds: resourceIDs,
		Region:            req.GetRegion(),
		SystemRead:        readable.System,
		OrganizationIds:   readable.Organizations,
		WorkspaceIds:      readable.Workspaces,
		ResourceIds:       readable.Resources,
	})
	if err != nil {
		return nil, fmt.Errorf("list cron jobs: %w", err)
	}
	visible := make([]uuid.UUID, 0, len(jobs))
	for _, job := range jobs {
		visible = append(visible, job.ResourceID)
	}
	window := genDb.QueryCronRunBucketsParams{
		ResourceIds: visible, EnvironmentID: environmentID, Region: req.GetRegion(),
		Since: req.GetStartTime().AsTime(), Until: req.GetEndTime().AsTime(), BucketCount: req.GetBucketCount(),
	}
	buckets, err := s.queries.QueryCronRunBuckets(ctx, window)
	if err != nil {
		return nil, fmt.Errorf("query cron run buckets: %w", err)
	}
	stats, err := s.queries.QueryCronRunStats(ctx, genDb.QueryCronRunStatsParams{
		ResourceIds: visible, EnvironmentID: environmentID, Region: req.GetRegion(),
		Since: window.Since, Until: window.Until,
	})
	if err != nil {
		return nil, fmt.Errorf("query cron run stats: %w", err)
	}
	runIDs := make([]uuid.UUID, 0, len(buckets)+2*len(jobs))
	for _, row := range buckets {
		runIDs = append(runIDs, row.WorstID)
	}
	for _, row := range stats {
		runIDs = append(runIDs, row.LongestFinishedID)
	}
	for _, job := range jobs {
		runIDs = append(runIDs, job.LastFinishedID)
	}
	runs, err := s.runsByID(ctx, runIDs)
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
		cron.LastFinishedRun = runs[job.LastFinishedID]
		activity[job.ResourceID] = cron
		crons = append(crons, cron)
	}
	for _, row := range stats {
		counts := &deploymentv1.CronRunCounts{
			Succeeded: row.Succeeded, Retried: row.Retried, Failed: row.Failed, TimedOut: row.TimedOut,
			Canceled: row.Canceled, Missed: row.Missed, Active: row.Active,
		}
		cron := activity[row.ResourceID]
		cron.Stats = &deploymentv1.CronRunStats{
			Counts: counts, MedianDuration: secondsDuration(row.MedianSeconds), LongestRun: runs[row.LongestFinishedID],
		}
		if finished := row.Succeeded + row.Failed + row.TimedOut; finished > 0 {
			cron.Stats.SuccessRate = new(float64(row.Succeeded) / float64(finished))
		}
	}
	for _, row := range buckets {
		cron := activity[row.ResourceID]
		cron.Buckets = append(cron.Buckets, &deploymentv1.CronRunBucket{
			Index: row.Bucket,
			Counts: &deploymentv1.CronRunCounts{
				Succeeded: row.Succeeded, Retried: row.Retried, Failed: row.Failed, TimedOut: row.TimedOut,
				Canceled: row.Canceled, Missed: row.Missed, Active: row.Active,
			},
			LongestDuration: secondsDuration(row.LongestSeconds),
			MedianDuration:  secondsDuration(row.MedianSeconds),
			WorstRun:        runs[row.WorstID],
		})
	}
	return &resourcev1.QueryCronActivityResponse{Crons: crons}, nil
}

// runsByID converts the runs with the IDs, skipping the nil UUID.
func (s *ResourceServer) runsByID(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*deploymentv1.CronRun, error) {
	rows, err := s.queries.ListCronRunsByID(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list cron runs by id: %w", err)
	}
	protos, err := cronRunsProto(ctx, s.queries, rows, false)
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
	var schedules []placedSchedule
	if err = json.Unmarshal(job.PlacedSchedules, &schedules); err != nil {
		return nil, fmt.Errorf("decode placed schedules of %s: %w", job.ResourceID, err)
	}
	times, err := nextCronRuns(schedules, now)
	if err != nil {
		return nil, fmt.Errorf("next runs of %s: %w", job.ResourceID, err)
	}
	for _, at := range times {
		cron.NextRuns = append(cron.NextRuns, timestamppb.New(at))
	}
	return cron, nil
}

// placedSchedule is the schedule of a cron version placed in a region.
type placedSchedule struct {
	Schedule string `json:"schedule"`
	TimeZone string `json:"timeZone"`
}

// nextCronRuns is every time one of the schedules is due in the horizon after now, and at least the
// first minNextCronRuns, at most maxNextCronRuns.
func nextCronRuns(schedules []placedSchedule, now time.Time) ([]time.Time, error) {
	horizon := now.Add(nextCronRunsHorizon)
	var times []time.Time
	for _, placed := range schedules {
		schedule, err := locov1alpha1.ParseCronSchedule(placed.Schedule, placed.TimeZone)
		if err != nil {
			return nil, err
		}
		for at, n := schedule.Next(now), 0; !at.IsZero() && n < maxNextCronRuns; at, n = schedule.Next(at), n+1 {
			if at.After(horizon) && n >= minNextCronRuns {
				break
			}
			times = append(times, at)
		}
	}
	slices.SortFunc(times, time.Time.Compare)
	times = slices.CompactFunc(times, time.Time.Equal)
	for kept, at := range times {
		wanted := kept < minNextCronRuns || !at.After(horizon)
		if !wanted || kept == maxNextCronRuns {
			return times[:kept], nil
		}
	}
	return times, nil
}

func secondsDuration(seconds float64) *durationpb.Duration {
	return durationpb.New(time.Duration(seconds * float64(time.Second)))
}
