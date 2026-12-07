package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/rogpeppe/go-internal/testscript"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpcerr"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	fakeSucceededRunID = "00000000-0000-7000-8000-000000000901"
	fakeFailedRunID    = "00000000-0000-7000-8000-000000000902"
	fakeMissedRunID    = "00000000-0000-7000-8000-000000000903"
	fakeJobName        = "resource-job-29000000"
)

// fakeJob is the job state the fake keeps: runs, Run now requests and pauses.
type fakeJob struct {
	runs     []*deploymentv1.JobRun
	outcome  deploymentv1.JobRunOutcome
	triggers []*resourcev1.TriggerJobRunRequest
	paused   []*resourcev1.SetJobPausedRequest
	canceled []string
}

// cmdFakeJob runs a job subcommand of fakeapi and reports whether args named one.
func cmdFakeJob(ts *testscript.TestScript, api *fakeAPI, neg bool, args []string) bool {
	api.mu.Lock()
	defer api.mu.Unlock()
	job := &api.platform.job
	switch args[0] {
	case "job":
		if neg || len(args) < 3 {
			ts.Fatalf("usage: fakeapi job <name> <region>...")
		}
		addFakeJob(api.platform, args[1], args[2:])
	case "job-manual":
		requireArgs(ts, neg, args, 1, "fakeapi job-manual")
		for _, res := range api.platform.resources {
			if res.GetType() != resourcev1.ResourceType_RESOURCE_TYPE_JOB {
				continue
			}
			for _, env := range res.GetEnvironments() {
				env.GetSpec().GetJob().Schedule = ""
			}
			for _, env := range res.GetEnvironmentStatuses() {
				for _, region := range env.GetRegions() {
					region.GetJob().NextRunAt = nil
				}
			}
		}
	case "job-outcome":
		requireArgs(ts, neg, args, 2, "fakeapi job-outcome <succeeded|failed|running|pending>")
		value := deploymentv1.JobRunOutcome_value["JOB_RUN_OUTCOME_"+strings.ToUpper(args[1])]
		job.outcome = deploymentv1.JobRunOutcome(value)
	case "job-triggered":
		requireArgs(ts, neg, args, 2, "fakeapi job-triggered <region or ''>")
		if !slices.ContainsFunc(job.triggers, func(req *resourcev1.TriggerJobRunRequest) bool {
			return req.GetRegion() == args[1]
		}) {
			ts.Fatalf("fakeapi: no Run now for region %q in %v", args[1], job.triggers)
		}
	case "job-paused":
		requireArgs(ts, neg, args, 2, "fakeapi job-paused <true|false>")
		if len(job.paused) == 0 || strconv.FormatBool(job.paused[len(job.paused)-1].GetPaused()) != args[1] {
			ts.Fatalf("fakeapi: last SetJobPaused = %v, want paused %s", job.paused, args[1])
		}
	case "job-canceled":
		requireArgs(ts, neg, args, 2, "fakeapi job-canceled <run id>")
		if !slices.Contains(job.canceled, args[1]) {
			ts.Fatalf("fakeapi: %s was not canceled; canceled: %v", args[1], job.canceled)
		}
	case "log-query":
		requireArgs(ts, neg, args, 2, "fakeapi log-query <query>")
		queries := api.platform.logQueries
		if len(queries) == 0 || queries[len(queries)-1].GetParams().GetQuery() != args[1] {
			ts.Fatalf("fakeapi: last log query is not %q: %v", args[1], queries)
		}
	default:
		return false
	}
	return true
}

// addFakeJob adds a job deployed to regions with one succeeded run, one failed run that
// retried once, and one scheduled time missed while the failed run was still going.
func addFakeJob(platform *fakePlatform, name string, regions []string) {
	platform.addResource(name)
	id, _ := platform.resourceID(name)
	now := time.Now()
	at := func(d time.Duration) *timestamppb.Timestamp { return timestamppb.New(now.Add(d)) }
	succeeded := &deploymentv1.JobRun{
		Id:            fakeSucceededRunID,
		ResourceId:    id,
		EnvironmentId: fakeEnvironmentID,
		DeploymentId:  "dep-job",
		Region:        regions[0],
		Trigger:       deploymentv1.JobRunTrigger_JOB_RUN_TRIGGER_SCHEDULE,
		ScheduledAt: at(
			-21 * time.Hour,
		),
		StartedAt:    at(-21 * time.Hour),
		FinishedAt:   at(-21*time.Hour + 42*time.Second),
		Outcome:      deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_SUCCEEDED,
		JobName:      fakeJobName,
		ExitCode:     new(int32(0)),
		AttemptCount: 1,
		Attempts: []*deploymentv1.JobRunAttempt{{
			PodName: fakeJobName + "-abcde", StartedAt: at(-21 * time.Hour),
			FinishedAt: at(-21*time.Hour + 42*time.Second), ExitCode: new(int32(0)), Reason: "Completed",
		}},
	}
	failed := &deploymentv1.JobRun{
		Id: fakeFailedRunID, ResourceId: id, EnvironmentId: fakeEnvironmentID, DeploymentId: "dep-job",
		Region: regions[0], Trigger: deploymentv1.JobRunTrigger_JOB_RUN_TRIGGER_MANUAL,
		ScheduledAt: at(-time.Hour), StartedAt: at(-time.Hour), FinishedAt: at(-time.Hour + 2*time.Minute),
		Outcome: deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_FAILED, Message: "exited with code 1",
		JobName: fakeJobName + "-m", ExitCode: new(int32(1)), AttemptCount: 2,
	}
	missed := &deploymentv1.JobRun{
		Id: fakeMissedRunID, ResourceId: id, EnvironmentId: fakeEnvironmentID, Region: regions[0],
		Trigger: deploymentv1.JobRunTrigger_JOB_RUN_TRIGGER_SCHEDULE, ScheduledAt: at(-time.Hour + time.Minute),
		Outcome:      deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_MISSED,
		MissedReason: deploymentv1.JobMissedReason_JOB_MISSED_REASON_STILL_RUNNING, BlockedByRunId: fakeFailedRunID,
	}
	platform.job.runs = append(platform.job.runs, missed, failed, succeeded)
	targets := map[string]*resourcev1.RegionTarget{}
	statuses := make([]*resourcev1.RegionStatus, 0, len(regions))
	for _, region := range regions {
		targets[region] = &resourcev1.RegionTarget{Enabled: true, Cpu: "100m", Memory: "256Mi"}
		statuses = append(statuses, &resourcev1.RegionStatus{
			Region: region, Status: resourcev1.ResourceStatus_RESOURCE_STATUS_DEGRADED,
			Job: &resourcev1.JobRegionStatus{NextRunAt: at(3 * time.Hour), LastFinishedRun: failed},
		})
	}
	for _, res := range platform.resources {
		if res.GetId() != id {
			continue
		}
		res.Type = resourcev1.ResourceType_RESOURCE_TYPE_JOB
		res.Environments = []*resourcev1.ResourceEnvironment{{
			EnvironmentId: fakeEnvironmentID,
			Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Job{Job: &resourcev1.JobSpec{
				Regions: targets, Schedule: "0 3 * * *", TimeZone: "America/New_York", Retries: new(int32(1)),
			}}},
		}}
		res.EnvironmentStatuses = []*resourcev1.EnvironmentStatus{{
			EnvironmentId: fakeEnvironmentID, EnvironmentSlug: fakeEnvironmentName,
			Status: resourcev1.ResourceStatus_RESOURCE_STATUS_DEGRADED, Regions: statuses,
		}}
	}
}

func (s *fakeResourceService) ListJobRuns(
	_ context.Context,
	req *resourcev1.ListJobRunsRequest,
) (*resourcev1.ListJobRunsResponse, error) {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	var runs []*deploymentv1.JobRun
	for _, run := range s.api.platform.job.runs {
		matchesOutcome := len(req.GetOutcomes()) == 0 || slices.Contains(req.GetOutcomes(), run.GetOutcome())
		if run.GetResourceId() == req.GetResourceId() && matchesOutcome {
			runs = append(runs, &deploymentv1.JobRun{
				Id: run.GetId(), Region: run.GetRegion(), Trigger: run.GetTrigger(), Outcome: run.GetOutcome(),
				ScheduledAt: run.GetScheduledAt(), StartedAt: run.GetStartedAt(), FinishedAt: run.GetFinishedAt(),
				ExitCode: run.ExitCode, AttemptCount: run.GetAttemptCount(), MissedReason: run.GetMissedReason(),
				BlockedByRunId: run.GetBlockedByRunId(),
			})
		}
	}
	return &resourcev1.ListJobRunsResponse{Runs: runs}, nil
}

func (s *fakeResourceService) GetJobRun(
	_ context.Context,
	req *resourcev1.GetJobRunRequest,
) (*resourcev1.GetJobRunResponse, error) {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	for _, run := range s.api.platform.job.runs {
		if run.GetId() != req.GetRunId() {
			continue
		}
		advance := s.api.platform.job.outcome != deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_PENDING
		if advance && run.GetOutcome() == deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_PENDING {
			run.Outcome = s.api.platform.job.outcome
			run.StartedAt, run.JobName = timestamppb.Now(), fakeJobName+"-now"
			if run.GetOutcome() != deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_RUNNING {
				run.FinishedAt = timestamppb.Now()
			}
		}
		return &resourcev1.GetJobRunResponse{Run: run}, nil
	}
	return nil, rpcerr.New(connect.CodeNotFound, errFakeResourceNotFound)
}

func (s *fakeResourceService) TriggerJobRun(
	_ context.Context,
	req *resourcev1.TriggerJobRunRequest,
) (*resourcev1.TriggerJobRunResponse, error) {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	job := &s.api.platform.job
	job.triggers = append(job.triggers, req)
	var regions []string
	for _, res := range s.api.platform.resources {
		if res.GetId() == req.GetResourceId() {
			for region := range res.GetEnvironments()[0].GetSpec().GetJob().GetRegions() {
				regions = append(regions, region)
			}
		}
	}
	if req.Region != nil {
		regions = []string{req.GetRegion()}
	}
	slices.Sort(regions)
	runs := make([]*deploymentv1.JobRun, 0, len(regions))
	for _, region := range regions {
		run := &deploymentv1.JobRun{
			Id: fmt.Sprintf("00000000-0000-7000-8000-%012d", 910+len(job.runs)), ResourceId: req.GetResourceId(),
			Region: region, Trigger: deploymentv1.JobRunTrigger_JOB_RUN_TRIGGER_MANUAL,
			ScheduledAt: timestamppb.Now(), Outcome: deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_PENDING,
		}
		if job.outcome == deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_UNSPECIFIED {
			job.outcome = deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_SUCCEEDED
		}
		job.runs = append(job.runs, run)
		runs = append(runs, run)
	}
	return &resourcev1.TriggerJobRunResponse{Runs: runs}, nil
}

func (s *fakeResourceService) CancelJobRun(
	_ context.Context,
	req *resourcev1.CancelJobRunRequest,
) (*resourcev1.CancelJobRunResponse, error) {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	for _, run := range s.api.platform.job.runs {
		if run.GetId() != req.GetRunId() {
			continue
		}
		s.api.platform.job.canceled = append(s.api.platform.job.canceled, run.GetId())
		if run.GetOutcome() == deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_PENDING {
			run.Outcome = deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_CANCELED
		}
		return &resourcev1.CancelJobRunResponse{Run: run}, nil
	}
	return nil, rpcerr.New(connect.CodeNotFound, errFakeResourceNotFound)
}

func (s *fakeResourceService) SetJobPaused(
	_ context.Context,
	req *resourcev1.SetJobPausedRequest,
) (*resourcev1.SetJobPausedResponse, error) {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	s.api.platform.job.paused = append(s.api.platform.job.paused, req)
	return &resourcev1.SetJobPausedResponse{}, nil
}
