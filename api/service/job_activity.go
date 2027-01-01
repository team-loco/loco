package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/reqctx"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	// nextJobRunsHorizon is how far ahead JobActivity.next_runs lists every scheduled time.
	nextJobRunsHorizon = 24 * time.Hour
	// minNextJobRuns is how many scheduled times next_runs lists past the horizon.
	minNextJobRuns = 3
	// maxNextJobRuns bounds next_runs; a schedule at the 5-minute minimum has 288 times a day.
	maxNextJobRuns = 300
)

// QueryJobActivity summarizes the runs and schedule of the jobs the caller can read in one environment.
func (s *ResourceServer) QueryJobActivity(
	ctx context.Context,
	req *resourcev1.QueryJobActivityRequest,
) (*resourcev1.QueryJobActivityResponse, error) {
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
	systemRead, err := s.systemReadsEnvironment(ctx, p, environmentID)
	if err != nil {
		return nil, err
	}
	jobs, err := s.queries.ListJobActivityJobs(ctx, genDb.ListJobActivityJobsParams{
		EnvironmentID:     environmentID,
		FilterResourceIds: resourceIDs,
		Region:            req.GetRegion(),
		SystemRead:        systemRead,
		OrganizationIds:   readable.Organizations,
		WorkspaceIds:      readable.Workspaces,
		ResourceIds:       readable.Resources,
	})
	if err != nil {
		return nil, fmt.Errorf("list jobs: %w", err)
	}
	visible := make([]uuid.UUID, 0, len(jobs))
	for _, job := range jobs {
		visible = append(visible, job.ResourceID)
	}
	window := genDb.QueryJobRunBucketsParams{
		ResourceIds: visible, EnvironmentID: environmentID, Region: req.GetRegion(),
		Since: req.GetStartTime().AsTime(), Until: req.GetEndTime().AsTime(), BucketCount: req.GetBucketCount(),
	}
	buckets, err := s.queries.QueryJobRunBuckets(ctx, window)
	if err != nil {
		return nil, fmt.Errorf("query job run buckets: %w", err)
	}
	stats, err := s.queries.QueryJobRunStats(ctx, genDb.QueryJobRunStatsParams{
		ResourceIds: visible, EnvironmentID: environmentID, Region: req.GetRegion(),
		Since: window.Since, Until: window.Until,
	})
	if err != nil {
		return nil, fmt.Errorf("query job run stats: %w", err)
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
	activity := make(map[uuid.UUID]*resourcev1.JobActivity, len(jobs))
	entries := make([]*resourcev1.JobActivity, 0, len(jobs))
	now := time.Now()
	for _, job := range jobs {
		entry, jobErr := jobActivityOf(job, now)
		if jobErr != nil {
			return nil, jobErr
		}
		entry.LastFinishedRun = runs[job.LastFinishedID]
		activity[job.ResourceID] = entry
		entries = append(entries, entry)
	}
	for _, row := range stats {
		counts := &deploymentv1.JobRunCounts{
			Succeeded: row.Succeeded, Retried: row.Retried, Failed: row.Failed, TimedOut: row.TimedOut,
			Canceled: row.Canceled, Missed: row.Missed, Active: row.Active,
		}
		entry := activity[row.ResourceID]
		entry.Stats = &deploymentv1.JobRunStats{
			Counts: counts, MedianDuration: secondsDuration(row.MedianSeconds), LongestRun: runs[row.LongestFinishedID],
		}
		if finished := row.Succeeded + row.Failed + row.TimedOut; finished > 0 {
			entry.Stats.SuccessRate = new(float64(row.Succeeded) / float64(finished))
		}
	}
	for _, row := range buckets {
		entry := activity[row.ResourceID]
		entry.Buckets = append(entry.Buckets, &deploymentv1.JobRunBucket{
			Index: row.Bucket,
			Counts: &deploymentv1.JobRunCounts{
				Succeeded: row.Succeeded, Retried: row.Retried, Failed: row.Failed, TimedOut: row.TimedOut,
				Canceled: row.Canceled, Missed: row.Missed, Active: row.Active,
			},
			LongestDuration: secondsDuration(row.LongestSeconds),
			MedianDuration:  secondsDuration(row.MedianSeconds),
			WorstRun:        runs[row.WorstID],
		})
	}
	return &resourcev1.QueryJobActivityResponse{Jobs: entries}, nil
}

// runsByID converts the runs with the IDs, skipping the nil UUID.
func (s *ResourceServer) runsByID(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*deploymentv1.JobRun, error) {
	rows, err := s.queries.ListJobRunsByID(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list job runs by id: %w", err)
	}
	protos, err := jobRunsProto(ctx, s.queries, rows, false)
	if err != nil {
		return nil, err
	}
	runs := make(map[uuid.UUID]*deploymentv1.JobRun, len(protos))
	for _, run := range protos {
		runs[uuid.MustParse(run.GetId())] = run
	}
	return runs, nil
}

// jobActivityOf is a job's next scheduled times and pause, with empty statistics.
func jobActivityOf(job genDb.ListJobActivityJobsRow, now time.Time) (*resourcev1.JobActivity, error) {
	spec, err := converter.DeserializeResourceSpec(job.Spec, genDb.ResourceTypeJob)
	if err != nil {
		return nil, fmt.Errorf("decode job configuration of %s: %w", job.ResourceID, err)
	}
	entry := &resourcev1.JobActivity{
		ResourceId: job.ResourceID.String(),
		Stats: &deploymentv1.JobRunStats{
			Counts:         &deploymentv1.JobRunCounts{},
			MedianDuration: &durationpb.Duration{},
		},
	}
	if spec.GetJob().GetPaused() {
		entry.Pause = &resourcev1.JobPause{}
		if job.PausedAt != nil {
			entry.Pause.PausedAt = timestamppb.New(*job.PausedAt)
		}
		if job.PausedBy != nil {
			if entry.Pause.PausedBy, err = principalSnapshot(job.PausedBy); err != nil {
				return nil, err
			}
		}
		return entry, nil
	}
	var schedules []placedSchedule
	if err = json.Unmarshal(job.PlacedSchedules, &schedules); err != nil {
		return nil, fmt.Errorf("decode placed schedules of %s: %w", job.ResourceID, err)
	}
	times, err := nextJobRuns(schedules, now)
	if err != nil {
		return nil, fmt.Errorf("next runs of %s: %w", job.ResourceID, err)
	}
	for _, at := range times {
		entry.NextRuns = append(entry.NextRuns, timestamppb.New(at))
	}
	return entry, nil
}

// placedSchedule is the schedule of a job version placed in a region.
type placedSchedule struct {
	Schedule string `json:"schedule"`
	TimeZone string `json:"timeZone"`
}

// nextJobRuns is every time one of the schedules is due in the horizon after now, and at least the
// first minNextJobRuns, at most maxNextJobRuns.
func nextJobRuns(schedules []placedSchedule, now time.Time) ([]time.Time, error) {
	horizon := now.Add(nextJobRunsHorizon)
	var times []time.Time
	for _, placed := range schedules {
		if (&locov1alpha1.JobSpec{Schedule: placed.Schedule}).Manual() {
			continue
		}
		schedule, err := locov1alpha1.ParseCronSchedule(placed.Schedule, placed.TimeZone)
		if err != nil {
			return nil, err
		}
		for at, n := schedule.Next(now), 0; !at.IsZero() && n < maxNextJobRuns; at, n = schedule.Next(at), n+1 {
			if at.After(horizon) && n >= minNextJobRuns {
				break
			}
			times = append(times, at)
		}
	}
	slices.SortFunc(times, time.Time.Compare)
	times = slices.CompactFunc(times, time.Time.Equal)
	for kept, at := range times {
		wanted := kept < minNextJobRuns || !at.After(horizon)
		if !wanted || kept == maxNextJobRuns {
			return times[:kept], nil
		}
	}
	return times, nil
}

func secondsDuration(seconds float64) *durationpb.Duration {
	return durationpb.New(time.Duration(seconds * float64(time.Second)))
}

// systemReadsEnvironment reports whether an installation role lets the caller read every resource of
// the environment.
func (s *ResourceServer) systemReadsEnvironment(
	ctx context.Context, p reqctx.Principal, environmentID uuid.UUID,
) (bool, error) {
	if !s.authz.ReadableEntities(p.Scopes).System {
		return false, nil
	}
	env, err := s.queries.GetEnvironmentByID(ctx, environmentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("get environment %s: %w", environmentID, err)
	}
	return systemReach(ctx, s.authz, p, actions.New(actions.ListResources, env.WorkspaceID))
}
