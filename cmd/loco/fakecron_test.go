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
	fakeJobName        = "resource-cron-29000000"
)

// fakeCron is the cron job state the fake keeps: runs, Run now requests and pauses.
type fakeCron struct {
	runs     []*deploymentv1.CronRun
	outcome  deploymentv1.CronRunOutcome
	triggers []*resourcev1.TriggerCronRunRequest
	paused   []*resourcev1.SetCronPausedRequest
	canceled []string
}

// cmdFakeCron runs a cron subcommand of fakeapi and reports whether args named one.
func cmdFakeCron(ts *testscript.TestScript, api *fakeAPI, neg bool, args []string) bool {
	api.mu.Lock()
	defer api.mu.Unlock()
	cron := &api.platform.cron
	switch args[0] {
	case "cron":
		if neg || len(args) < 3 {
			ts.Fatalf("usage: fakeapi cron <name> <region>...")
		}
		addFakeCron(api.platform, args[1], args[2:])
	case "cron-outcome":
		requireArgs(ts, neg, args, 2, "fakeapi cron-outcome <succeeded|failed|running|pending>")
		value := deploymentv1.CronRunOutcome_value["CRON_RUN_OUTCOME_"+strings.ToUpper(args[1])]
		cron.outcome = deploymentv1.CronRunOutcome(value)
	case "cron-triggered":
		requireArgs(ts, neg, args, 2, "fakeapi cron-triggered <region or ''>")
		if !slices.ContainsFunc(cron.triggers, func(req *resourcev1.TriggerCronRunRequest) bool {
			return req.GetRegion() == args[1]
		}) {
			ts.Fatalf("fakeapi: no Run now for region %q in %v", args[1], cron.triggers)
		}
	case "cron-paused":
		requireArgs(ts, neg, args, 2, "fakeapi cron-paused <true|false>")
		if len(cron.paused) == 0 || strconv.FormatBool(cron.paused[len(cron.paused)-1].GetPaused()) != args[1] {
			ts.Fatalf("fakeapi: last SetCronPaused = %v, want paused %s", cron.paused, args[1])
		}
	case "cron-canceled":
		requireArgs(ts, neg, args, 2, "fakeapi cron-canceled <run id>")
		if !slices.Contains(cron.canceled, args[1]) {
			ts.Fatalf("fakeapi: %s was not canceled; canceled: %v", args[1], cron.canceled)
		}
	case "log-query":
		requireArgs(ts, neg, args, 2, "fakeapi log-query <query>")
		queries := api.platform.logQueries
		if len(queries) == 0 || queries[len(queries)-1].GetQuery() != args[1] {
			ts.Fatalf("fakeapi: last log query is not %q: %v", args[1], queries)
		}
	default:
		return false
	}
	return true
}

// addFakeCron adds a cron job deployed to regions with one succeeded run, one failed run that
// retried once, and one scheduled time missed while the failed run was still going.
func addFakeCron(platform *fakePlatform, name string, regions []string) {
	platform.addResource(name)
	id, _ := platform.resourceID(name)
	now := time.Now()
	at := func(d time.Duration) *timestamppb.Timestamp { return timestamppb.New(now.Add(d)) }
	succeeded := &deploymentv1.CronRun{
		Id:            fakeSucceededRunID,
		ResourceId:    id,
		EnvironmentId: fakeEnvironmentID,
		DeploymentId:  "dep-cron",
		Region:        regions[0],
		Trigger:       deploymentv1.CronRunTrigger_CRON_RUN_TRIGGER_SCHEDULE,
		ScheduledAt: at(
			-21 * time.Hour,
		),
		StartedAt:    at(-21 * time.Hour),
		FinishedAt:   at(-21*time.Hour + 42*time.Second),
		Outcome:      deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_SUCCEEDED,
		JobName:      fakeJobName,
		ExitCode:     new(int32(0)),
		AttemptCount: 1,
		Attempts: []*deploymentv1.CronRunAttempt{{
			PodName: fakeJobName + "-abcde", StartedAt: at(-21 * time.Hour),
			FinishedAt: at(-21*time.Hour + 42*time.Second), ExitCode: new(int32(0)), Reason: "Completed",
		}},
	}
	failed := &deploymentv1.CronRun{
		Id: fakeFailedRunID, ResourceId: id, EnvironmentId: fakeEnvironmentID, DeploymentId: "dep-cron",
		Region: regions[0], Trigger: deploymentv1.CronRunTrigger_CRON_RUN_TRIGGER_MANUAL,
		ScheduledAt: at(-time.Hour), StartedAt: at(-time.Hour), FinishedAt: at(-time.Hour + 2*time.Minute),
		Outcome: deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_FAILED, Message: "exited with code 1",
		JobName: fakeJobName + "-m", ExitCode: new(int32(1)), AttemptCount: 2,
	}
	missed := &deploymentv1.CronRun{
		Id: fakeMissedRunID, ResourceId: id, EnvironmentId: fakeEnvironmentID, Region: regions[0],
		Trigger: deploymentv1.CronRunTrigger_CRON_RUN_TRIGGER_SCHEDULE, ScheduledAt: at(-time.Hour + time.Minute),
		Outcome:      deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_MISSED,
		MissedReason: deploymentv1.CronMissedReason_CRON_MISSED_REASON_STILL_RUNNING, BlockedByRunId: fakeFailedRunID,
	}
	platform.cron.runs = append(platform.cron.runs, missed, failed, succeeded)
	targets := map[string]*resourcev1.RegionTarget{}
	statuses := make([]*resourcev1.RegionStatus, 0, len(regions))
	for _, region := range regions {
		targets[region] = &resourcev1.RegionTarget{Enabled: true, Cpu: "100m", Memory: "256Mi"}
		statuses = append(statuses, &resourcev1.RegionStatus{
			Region: region, Status: resourcev1.ResourceStatus_RESOURCE_STATUS_DEGRADED,
			Cron: &resourcev1.CronRegionStatus{NextRunAt: at(3 * time.Hour), LastFinishedRun: failed},
		})
	}
	for _, res := range platform.resources {
		if res.GetId() != id {
			continue
		}
		res.Type = resourcev1.ResourceType_RESOURCE_TYPE_CRON
		res.Environments = []*resourcev1.ResourceEnvironment{{
			EnvironmentId: fakeEnvironmentID,
			Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Cron{Cron: &resourcev1.CronSpec{
				Regions: targets, Schedule: "0 3 * * *", TimeZone: "America/New_York", Retries: new(int32(1)),
			}}},
		}}
		res.EnvironmentStatuses = []*resourcev1.EnvironmentStatus{{
			EnvironmentId: fakeEnvironmentID, EnvironmentSlug: fakeEnvironmentName,
			Status: resourcev1.ResourceStatus_RESOURCE_STATUS_DEGRADED, Regions: statuses,
		}}
	}
}

func (s *fakeResourceService) ListCronRuns(
	_ context.Context,
	req *resourcev1.ListCronRunsRequest,
) (*resourcev1.ListCronRunsResponse, error) {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	var runs []*deploymentv1.CronRun
	for _, run := range s.api.platform.cron.runs {
		matchesOutcome := len(req.GetOutcomes()) == 0 || slices.Contains(req.GetOutcomes(), run.GetOutcome())
		if run.GetResourceId() == req.GetResourceId() && matchesOutcome {
			runs = append(runs, &deploymentv1.CronRun{
				Id: run.GetId(), Region: run.GetRegion(), Trigger: run.GetTrigger(), Outcome: run.GetOutcome(),
				ScheduledAt: run.GetScheduledAt(), StartedAt: run.GetStartedAt(), FinishedAt: run.GetFinishedAt(),
				ExitCode: run.ExitCode, AttemptCount: run.GetAttemptCount(), MissedReason: run.GetMissedReason(),
				BlockedByRunId: run.GetBlockedByRunId(),
			})
		}
	}
	return &resourcev1.ListCronRunsResponse{Runs: runs}, nil
}

func (s *fakeResourceService) GetCronRun(
	_ context.Context,
	req *resourcev1.GetCronRunRequest,
) (*resourcev1.GetCronRunResponse, error) {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	for _, run := range s.api.platform.cron.runs {
		if run.GetId() != req.GetRunId() {
			continue
		}
		advance := s.api.platform.cron.outcome != deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_PENDING
		if advance && run.GetOutcome() == deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_PENDING {
			run.Outcome = s.api.platform.cron.outcome
			run.StartedAt, run.JobName = timestamppb.Now(), fakeJobName+"-now"
			if run.GetOutcome() != deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_RUNNING {
				run.FinishedAt = timestamppb.Now()
			}
		}
		return &resourcev1.GetCronRunResponse{Run: run}, nil
	}
	return nil, rpcerr.New(connect.CodeNotFound, errFakeResourceNotFound)
}

func (s *fakeResourceService) TriggerCronRun(
	_ context.Context,
	req *resourcev1.TriggerCronRunRequest,
) (*resourcev1.TriggerCronRunResponse, error) {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	cron := &s.api.platform.cron
	cron.triggers = append(cron.triggers, req)
	var regions []string
	for _, res := range s.api.platform.resources {
		if res.GetId() == req.GetResourceId() {
			for region := range res.GetEnvironments()[0].GetSpec().GetCron().GetRegions() {
				regions = append(regions, region)
			}
		}
	}
	if req.Region != nil {
		regions = []string{req.GetRegion()}
	}
	slices.Sort(regions)
	runs := make([]*deploymentv1.CronRun, 0, len(regions))
	for _, region := range regions {
		run := &deploymentv1.CronRun{
			Id: fmt.Sprintf("00000000-0000-7000-8000-%012d", 910+len(cron.runs)), ResourceId: req.GetResourceId(),
			Region: region, Trigger: deploymentv1.CronRunTrigger_CRON_RUN_TRIGGER_MANUAL,
			ScheduledAt: timestamppb.Now(), Outcome: deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_PENDING,
		}
		if cron.outcome == deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_UNSPECIFIED {
			cron.outcome = deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_SUCCEEDED
		}
		cron.runs = append(cron.runs, run)
		runs = append(runs, run)
	}
	return &resourcev1.TriggerCronRunResponse{Runs: runs}, nil
}

func (s *fakeResourceService) CancelCronRun(
	_ context.Context,
	req *resourcev1.CancelCronRunRequest,
) (*resourcev1.CancelCronRunResponse, error) {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	for _, run := range s.api.platform.cron.runs {
		if run.GetId() != req.GetRunId() {
			continue
		}
		s.api.platform.cron.canceled = append(s.api.platform.cron.canceled, run.GetId())
		if run.GetOutcome() == deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_PENDING {
			run.Outcome = deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_CANCELED
		}
		return &resourcev1.CancelCronRunResponse{Run: run}, nil
	}
	return nil, rpcerr.New(connect.CodeNotFound, errFakeResourceNotFound)
}

func (s *fakeResourceService) SetCronPaused(
	_ context.Context,
	req *resourcev1.SetCronPausedRequest,
) (*resourcev1.SetCronPausedResponse, error) {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	s.api.platform.cron.paused = append(s.api.platform.cron.paused, req)
	return &resourcev1.SetCronPausedResponse{}, nil
}
