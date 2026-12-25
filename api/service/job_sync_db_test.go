package service

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	jobRunning   = deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_RUNNING
	jobSucceeded = deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_SUCCEEDED
	jobFailed    = deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_FAILED
	jobCanceled  = deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_CANCELED
)

// runReportFixture is a deployed resource the tests turn into a job, with its placement.
type runReportFixture struct {
	*deployFixture
	server       *AgentServer
	placementID  uuid.UUID
	deploymentID uuid.UUID
	generation   int64
}

func newRunReportFixture(t *testing.T) *runReportFixture {
	t.Helper()
	job := newJobFixture(t, testJobSchedule)
	f := job.deployFixture
	ctx := context.Background()
	placement := f.placement(t, f.clusterID)
	if _, err := f.pool.Exec(ctx, `UPDATE placements SET status = 'running', deployed = true
WHERE deployment_id = $1`, *placement.DeploymentID); err != nil {
		t.Fatalf("accept the version: %v", err)
	}
	generation, err := f.queries.BeginClusterSync(ctx, f.clusterID)
	if err != nil {
		t.Fatalf("begin sync: %v", err)
	}
	return &runReportFixture{
		deployFixture: f,
		server:        f.agentServer(),
		placementID:   placement.ID,
		deploymentID:  *placement.DeploymentID,
		generation:    generation,
	}
}

func (f *deployFixture) setJobSpec(t *testing.T, paused bool) {
	t.Helper()
	spec := `{"schedule":"* * * * *","regions":{"us-ca-1":{"enabled":true}},"paused":false}`
	if paused {
		spec = `{"schedule":"* * * * *","regions":{"us-ca-1":{"enabled":true}},"paused":true}`
	}
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE resource_environments SET spec = $2 WHERE resource_id = $1`, f.resourceID, spec); err != nil {
		t.Fatalf("set job spec: %v", err)
	}
}

// limitRunHistory sets how many runs the resource's organization keeps per job and environment.
func (f *deployFixture) limitRunHistory(t *testing.T, keep int) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `
INSERT INTO org_limit_overrides (org_id, job_run_history, reason)
SELECT w.org_id, $2, 'test' FROM resources r JOIN workspaces w ON w.id = r.workspace_id WHERE r.id = $1`,
		f.resourceID, keep); err != nil {
		t.Fatalf("set the run history limit: %v", err)
	}
}

func (f *runReportFixture) report(
	jobUID string,
	outcome deploymentv1.JobRunOutcome,
	tick time.Time,
) *agentv1.JobRunReport {
	report := &agentv1.JobRunReport{
		PlacementId:  f.placementID.String(),
		JobUid:       jobUID,
		JobName:      "resource-" + f.resourceID.String() + "-1",
		RunId:        scheduledRunID(jobUID).String(),
		Trigger:      deploymentv1.JobRunTrigger_JOB_RUN_TRIGGER_SCHEDULE,
		DeploymentId: f.deploymentID.String(),
		ScheduledAt:  timestamppb.New(tick),
		Outcome:      outcome,
		StartedAt:    timestamppb.New(tick.Add(time.Second)),
		Attempts: []*agentv1.JobRunAttemptReport{{
			PodUid: jobUID + "-pod", PodName: "pod-1", StartedAt: timestamppb.New(tick.Add(time.Second)),
		}},
	}
	if outcome != jobRunning {
		report.FinishedAt = timestamppb.New(tick.Add(time.Minute))
		exit := int32(0)
		if outcome == jobFailed {
			exit = 1
		}
		report.Attempts[0].ExitCode = &exit
		report.Attempts[0].FinishedAt = report.GetFinishedAt()
	}
	return report
}

// scheduledRunID is the run ID the controller gave the scheduled run of the Job jobUID.
func scheduledRunID(jobUID string) uuid.UUID {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(jobUID))
}

func (f *runReportFixture) record(t *testing.T, report *agentv1.JobRunReport) deploymentv1.JobRunOutcome {
	t.Helper()
	outcome, err := f.server.recordJobRun(context.Background(), f.clusterID, f.generation, report)
	if err != nil {
		t.Fatalf("record job run: %v", err)
	}
	return outcome
}

func (f *runReportFixture) runs(t *testing.T) []genDb.JobRun {
	t.Helper()
	rows, err := f.queries.ListJobRuns(context.Background(), genDb.ListJobRunsParams{
		ResourceID: f.resourceID, EnvironmentID: f.envID, Outcomes: []string{}, RowLimit: 100,
	})
	if err != nil {
		t.Fatalf("list job runs: %v", err)
	}
	return rows
}

func TestJobRunReportsAreIdempotentAndOnlyMoveForward(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	tick := time.Now().Truncate(time.Minute)

	if got := f.record(t, f.report("job-1", jobRunning, tick)); got != jobRunning {
		t.Fatalf("ack of the start = %s, want RUNNING", got)
	}
	if got := f.record(t, f.report("job-1", jobSucceeded, tick)); got != jobSucceeded {
		t.Fatalf("ack of the finish = %s, want SUCCEEDED", got)
	}
	if got := f.record(t, f.report("job-1", jobRunning, tick)); got != jobSucceeded {
		t.Fatalf("ack of a late start = %s, want the saved SUCCEEDED", got)
	}
	if got := f.record(t, f.report("job-1", jobSucceeded, tick)); got != jobSucceeded {
		t.Fatalf("ack of a replayed finish = %s, want SUCCEEDED", got)
	}

	runs := f.runs(t)
	if len(runs) != 1 {
		t.Fatalf("runs = %d, want one row for one Job", len(runs))
	}
	if runs[0].ID != scheduledRunID("job-1") {
		t.Fatalf("run ID = %s, want the reported %s", runs[0].ID, scheduledRunID("job-1"))
	}
	if runs[0].Outcome != genDb.JobRunOutcomeSucceeded || runs[0].FinishedAt == nil {
		t.Fatalf("run = %s finished %v, want succeeded with a finish time", runs[0].Outcome, runs[0].FinishedAt)
	}
	attempts, err := f.queries.ListJobRunAttempts(context.Background(), []uuid.UUID{runs[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(attempts) != 1 || attempts[0].ExitCode == nil || *attempts[0].ExitCode != 0 {
		t.Fatalf("attempts = %+v, want one that exited 0", attempts)
	}
}

func TestJobRunFailureRecordsOneEventAndDegradesTheRegion(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	tick := time.Now().Truncate(time.Minute)

	f.record(t, f.report("job-1", jobRunning, tick))
	f.record(t, f.report("job-1", jobFailed, tick))
	f.record(t, f.report("job-1", jobFailed, tick))
	if n := f.count(
		t,
		`SELECT count(*) FROM events WHERE resource_id = $1 AND type = '`+events.JobRunFailed+`'`,
	); n != 1 {
		t.Fatalf("job.run.failed events = %d, want 1", n)
	}
	if got := f.regionStatus(t); got != resourcev1.ResourceStatus_RESOURCE_STATUS_DEGRADED {
		t.Fatalf("region status after a failed run = %s, want DEGRADED", got)
	}

	f.record(t, f.report("job-2", jobSucceeded, tick.Add(time.Minute)))
	if got := f.regionStatus(t); got != resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY {
		t.Fatalf("region status after a succeeded run = %s, want HEALTHY", got)
	}

	f.setJobSpec(t, true)
	if got := f.regionStatus(t); got != resourcev1.ResourceStatus_RESOURCE_STATUS_PAUSED {
		t.Fatalf("region status while paused = %s, want PAUSED", got)
	}
}

func (f *runReportFixture) regionStatus(t *testing.T) resourcev1.ResourceStatus {
	t.Helper()
	server := &ResourceServer{
		db: f.pool, queries: f.queries, clusterSilentAfter: ClusterSilentAfter(testHeartbeatInterval),
	}
	statuses, err := server.environmentStatuses(context.Background(), []uuid.UUID{f.resourceID})
	if err != nil {
		t.Fatalf("environment statuses: %v", err)
	}
	region := statuses[f.resourceID][0].GetRegions()[0]
	if region.GetJob() == nil {
		t.Fatal("a job region has no job status")
	}
	return region.GetStatus()
}

func TestJobRunReportForAGonePlacementIsAckedCanceled(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	report := f.report("job-1", jobSucceeded, time.Now())
	report.PlacementId = uuid.NewString()
	if got := f.record(t, report); got != jobCanceled {
		t.Fatalf("ack for an unknown placement = %s, want CANCELED", got)
	}
	if len(f.runs(t)) != 0 {
		t.Fatal("a report for an unknown placement saved a run")
	}
}

func TestManualJobRunReportAdvancesItsPendingRow(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	ctx := context.Background()
	var runID uuid.UUID
	if err := f.pool.QueryRow(ctx, `
INSERT INTO job_runs (resource_id, environment_id, cluster_id, region, trigger, scheduled_at, outcome)
VALUES ($1, $2, $3, 'us-ca-1', 'manual', now(), 'pending') RETURNING id`,
		f.resourceID, f.envID, f.clusterID).Scan(&runID); err != nil {
		t.Fatalf("queue a manual run: %v", err)
	}
	report := f.report("job-m", jobFailed, time.Now())
	report.RunId, report.Trigger = runID.String(), deploymentv1.JobRunTrigger_JOB_RUN_TRIGGER_MANUAL
	if got := f.record(t, report); got != jobFailed {
		t.Fatalf("ack = %s, want FAILED", got)
	}
	runs := f.runs(t)
	if len(runs) != 1 || runs[0].ID != runID || runs[0].JobUid == nil || *runs[0].JobUid != "job-m" {
		t.Fatalf("runs = %+v, want the queued run carrying the Job", runs)
	}
}

func TestJobRunHistoryKeepsTheNewestRuns(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	f.limitRunHistory(t, 2)
	tick := time.Now().Truncate(time.Minute)
	for i := range 3 {
		f.record(t, f.report(uuid.NewString(), jobSucceeded, tick.Add(time.Duration(i)*time.Minute)))
	}
	runs := f.runs(t)
	if len(runs) != 2 || !runs[0].ScheduledAt.Equal(tick.Add(2*time.Minute)) {
		t.Fatalf("runs kept = %d, newest %v; want the newest 2", len(runs), runs[0].ScheduledAt)
	}
}

func (f *runReportFixture) recordMissed(t *testing.T, ticks ...*agentv1.JobMissedTick) {
	t.Helper()
	report := &agentv1.JobMissedReport{
		PlacementNamespace: "loco-ws-env-test",
		PlacementName:      "resource-job",
		PlacementId:        f.placementID.String(),
		Ticks:              ticks,
	}
	if err := f.server.recordJobMissed(context.Background(), f.clusterID, f.generation, report); err != nil {
		t.Fatalf("record missed: %v", err)
	}
}

func missedTick(at time.Time, reason deploymentv1.JobMissedReason, blockedBy string) *agentv1.JobMissedTick {
	return &agentv1.JobMissedTick{ScheduledAt: timestamppb.New(at), Reason: reason, BlockedByJobName: blockedBy}
}

func TestMissedJobRunsAreRecordedOncePerScheduledTime(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	tick := time.Now().Truncate(time.Minute)
	running := f.report("job-1", jobRunning, tick)
	f.record(t, running)
	stillRunning := deploymentv1.JobMissedReason_JOB_MISSED_REASON_STILL_RUNNING
	ticks := []*agentv1.JobMissedTick{
		missedTick(tick.Add(time.Minute), stillRunning, running.GetJobName()),
		missedTick(tick.Add(2*time.Minute), stillRunning, running.GetJobName()),
		missedTick(tick.Add(3*time.Minute), deploymentv1.JobMissedReason_JOB_MISSED_REASON_CLUSTER_DOWN, ""),
	}
	f.recordMissed(t, ticks...)
	f.recordMissed(t, ticks...)
	f.recordMissed(t, missedTick(tick, deploymentv1.JobMissedReason_JOB_MISSED_REASON_CLUSTER_DOWN, ""))

	runs := f.runs(t)
	if len(runs) != 4 {
		t.Fatalf("runs = %d, want the running run and three missed runs, the run's own time not missed", len(runs))
	}
	blocker := runs[3].ID
	for i, run := range runs[:3] {
		reported := ticks[2-i]
		if run.Outcome != genDb.JobRunOutcomeMissed || !run.ScheduledAt.Equal(reported.GetScheduledAt().AsTime()) {
			t.Fatalf("run %d = %s at %v, want missed at %v", i, run.Outcome, run.ScheduledAt, reported.GetScheduledAt())
		}
		if run.MissedReason == nil || *run.MissedReason != jobMissedReasonName(reported.GetReason()) {
			t.Fatalf("missed run at %v has reason %v, want %s", run.ScheduledAt, run.MissedReason, reported.GetReason())
		}
		blocked := run.BlockedByRunID != nil && *run.BlockedByRunID == blocker
		if blocked != (reported.GetBlockedByJobName() != "") {
			t.Fatalf("missed run at %v blocked by %v, want the running run only when still running",
				run.ScheduledAt, run.BlockedByRunID)
		}
		if run.JobUid != nil || run.StartedAt != nil {
			t.Fatalf("missed run at %v has a Job or a start: %+v", run.ScheduledAt, run)
		}
	}
	if n := f.count(
		t,
		`SELECT count(*) FROM events WHERE resource_id = $1 AND type = '`+events.JobRunMissed+`'`,
	); n != 2 {
		t.Fatalf("job.run.missed events = %d, want one per reason", n)
	}
}

func TestARunReportReplacesAMissedRunOfItsScheduledTime(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	tick := time.Now().Truncate(time.Minute)
	f.recordMissed(t, missedTick(tick, deploymentv1.JobMissedReason_JOB_MISSED_REASON_CLUSTER_DOWN, ""))
	if got := f.record(t, f.report("job-late", jobSucceeded, tick)); got != jobSucceeded {
		t.Fatalf("ack = %s, want SUCCEEDED", got)
	}
	runs := f.runs(t)
	if len(runs) != 1 || runs[0].Outcome != genDb.JobRunOutcomeSucceeded || runs[0].MissedReason != nil {
		t.Fatalf("runs = %+v, want the missed time turned into the succeeded run", runs)
	}
	if runs[0].JobUid == nil || *runs[0].JobUid != "job-late" {
		t.Fatalf("run Job = %v, want job-late", runs[0].JobUid)
	}
	if runs[0].ID != scheduledRunID("job-late") {
		t.Fatalf("run ID = %s, want the reported %s", runs[0].ID, scheduledRunID("job-late"))
	}
	attempts := `SELECT count(*) FROM job_run_attempts a JOIN job_runs c ON c.id = a.run_id WHERE c.resource_id = $1`
	if n := f.count(t, attempts); n != 1 {
		t.Fatalf("attempts = %d, want the report's one", n)
	}
}

func TestJobRunHistoryCountsMissedRuns(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	f.limitRunHistory(t, 2)
	tick := time.Now().Truncate(time.Minute)
	f.record(t, f.report(uuid.NewString(), jobSucceeded, tick))
	f.record(t, f.report(uuid.NewString(), jobSucceeded, tick.Add(time.Minute)))
	f.recordMissed(t, missedTick(tick.Add(2*time.Minute), deploymentv1.JobMissedReason_JOB_MISSED_REASON_BACKLOG, ""))
	runs := f.runs(t)
	if len(runs) != 2 || runs[0].Outcome != genDb.JobRunOutcomeMissed ||
		!runs[1].ScheduledAt.Equal(tick.Add(time.Minute)) {
		t.Fatalf("runs kept = %+v; want the missed run and the newest succeeded run", runs)
	}
}

func TestJobRunHistoryKeepsARunningRunAndTheNewestFinishedOneBehindMissedRuns(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	f.limitRunHistory(t, 2)
	tick := time.Now().Truncate(time.Minute)
	finished := f.report("job-done", jobSucceeded, tick)
	f.record(t, finished)
	running := f.report("job-long", jobRunning, tick.Add(time.Minute))
	running.JobName = "job-long"
	f.record(t, running)
	ticks := make([]*agentv1.JobMissedTick, 0, 5)
	for i := range 5 {
		ticks = append(ticks, missedTick(tick.Add(time.Duration(i+2)*time.Minute),
			deploymentv1.JobMissedReason_JOB_MISSED_REASON_STILL_RUNNING, running.GetJobName()))
	}
	f.recordMissed(t, ticks...)
	f.recordMissed(t, ticks...)

	if n := f.count(
		t,
		`SELECT count(*) FROM events WHERE resource_id = $1 AND type = '`+events.JobRunMissed+`'`,
	); n != 1 {
		t.Fatalf("job.run.missed events = %d, want one: a replayed report brings back no pruned time", n)
	}
	outcomes := map[genDb.JobRunOutcome]int{}
	for _, run := range f.runs(t) {
		outcomes[run.Outcome]++
	}
	want := map[genDb.JobRunOutcome]int{
		genDb.JobRunOutcomeRunning: 1, genDb.JobRunOutcomeSucceeded: 1, genDb.JobRunOutcomeMissed: 2,
	}
	if !maps.Equal(outcomes, want) {
		t.Fatalf("runs kept = %v, want the running run, the newest finished run and the newest 2 missed", outcomes)
	}
}

func TestAReplayedMissedReportSkipsATimePrunedAtATieWithAnotherRegion(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	ctx := context.Background()
	f.limitRunHistory(t, 3)
	tick := time.Now().Truncate(time.Minute)
	ticks := []*agentv1.JobMissedTick{
		missedTick(tick, deploymentv1.JobMissedReason_JOB_MISSED_REASON_CLUSTER_DOWN, ""),
		missedTick(tick.Add(time.Minute), deploymentv1.JobMissedReason_JOB_MISSED_REASON_CLUSTER_DOWN, ""),
	}
	f.recordMissed(t, ticks...)
	for _, tk := range ticks {
		if _, err := f.pool.Exec(ctx, `
INSERT INTO job_runs (resource_id, environment_id, cluster_id, region, trigger, scheduled_at, outcome,
    missed_reason)
VALUES ($1, $2, $3, 'us-va-1', 'schedule', $4, 'missed', 'cluster_down')`,
			f.resourceID, f.envID, f.otherCluster, tk.GetScheduledAt().AsTime()); err != nil {
			t.Fatalf("record another region's missed run: %v", err)
		}
	}
	if _, err := f.queries.PruneJobRunHistory(ctx, genDb.PruneJobRunHistoryParams{
		ResourceID: f.resourceID, EnvironmentID: f.envID, Keep: 3,
	}); err != nil {
		t.Fatalf("prune: %v", err)
	}

	f.recordMissed(t, ticks...)
	if n := len(f.runs(t)); n != 3 {
		t.Fatalf("runs = %d, want the 3 kept and no pruned time brought back", n)
	}
	if n := f.count(
		t,
		`SELECT count(*) FROM events WHERE resource_id = $1 AND type = '`+events.JobRunMissed+`'`,
	); n != 1 {
		t.Fatalf("job.run.missed events = %d, want the first report's only", n)
	}
}

func TestDeploymentHistoryKeepsTheVersionOfAnUnfinishedRun(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	tick := time.Now()
	f.record(t, f.report("job-1", jobRunning, tick))
	f.supersedeVersion(t)
	if n := f.pruneToOne(t); n != 2 {
		t.Fatalf("deployments while the run goes = %d, want its version kept", n)
	}
	f.record(t, f.report("job-1", jobSucceeded, tick))
	if n := f.pruneToOne(t); n != 1 {
		t.Fatalf("deployments after the run finished = %d, want its version pruned", n)
	}
}

func TestJobReportsFromAReplacedStreamAreNotAcked(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	ctx := context.Background()
	if _, err := f.queries.BeginClusterSync(ctx, f.clusterID); err != nil {
		t.Fatalf("begin a newer sync: %v", err)
	}
	if _, err := f.server.recordJobRun(
		ctx,
		f.clusterID,
		f.generation,
		f.report("job-1", jobSucceeded, time.Now()),
	); err == nil {
		t.Fatal("a run report from a replaced stream was acked")
	}
	missed := &agentv1.JobMissedReport{
		PlacementNamespace: "loco-ws-env-test",
		PlacementName:      "resource-job",
		PlacementId:        f.placementID.String(),
		Ticks: []*agentv1.JobMissedTick{
			missedTick(time.Now(), deploymentv1.JobMissedReason_JOB_MISSED_REASON_CLUSTER_DOWN, ""),
		},
	}
	if err := f.server.recordJobMissed(ctx, f.clusterID, f.generation, missed); err == nil {
		t.Fatal("a missed report from a replaced stream was acked")
	}
	if len(f.runs(t)) != 0 {
		t.Fatal("a replaced stream's report saved a run")
	}
}

func TestJobRunReportKeepsOnlyVersionsOfItsResource(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	report := f.report("job-1", jobRunning, time.Now())
	report.DeploymentId = uuid.NewString()
	if got := f.record(t, report); got != jobRunning {
		t.Fatalf("ack = %s, want RUNNING", got)
	}
	if runs := f.runs(t); len(runs) != 1 || runs[0].DeploymentID != nil {
		t.Fatalf("runs = %+v, want one run without a version", runs)
	}
}

func TestManualJobRunReportFromAnotherJobLeavesTheRun(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	var runID uuid.UUID
	if err := f.pool.QueryRow(context.Background(), `
INSERT INTO job_runs (resource_id, environment_id, cluster_id, region, trigger, scheduled_at, outcome, job_uid)
VALUES ($1, $2, $3, 'us-ca-1', 'manual', now(), 'running', 'job-a') RETURNING id`,
		f.resourceID, f.envID, f.clusterID).Scan(&runID); err != nil {
		t.Fatalf("start a manual run: %v", err)
	}
	report := f.report("job-b", jobSucceeded, time.Now())
	report.RunId, report.Trigger = runID.String(), deploymentv1.JobRunTrigger_JOB_RUN_TRIGGER_MANUAL
	if got := f.record(t, report); got != jobCanceled {
		t.Fatalf("ack for another Job = %s, want CANCELED", got)
	}
	if runs := f.runs(t); runs[0].Outcome != genDb.JobRunOutcomeRunning {
		t.Fatalf("run outcome = %s, want it left running", runs[0].Outcome)
	}
}

func TestDeploymentHistoryKeepsVersionsTheInventoryHolds(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	ctx := context.Background()
	f.supersedeVersion(t)
	session := newSyncSession(f.server, f.clusterID, func(*agentv1.SyncResponse) error { return nil })
	session.generation = f.generation
	inventory := func(held ...string) {
		t.Helper()
		if _, _, err := session.recordPlacementInventory(ctx, &agentv1.Inventory{Entries: []*agentv1.InventoryEntry{{
			PlacementId: f.placementID.String(), Revision: 1, JobDeploymentIds: held,
		}}}); err != nil {
			t.Fatalf("record inventory: %v", err)
		}
	}
	inventory("edited-by-hand", f.deploymentID.String())
	if n := f.pruneToOne(t); n != 2 {
		t.Fatalf("deployments while a Job of the old version is held = %d, want it kept", n)
	}
	inventory()
	if n := f.pruneToOne(t); n != 1 {
		t.Fatalf("deployments once no Job is held = %d, want the old version pruned", n)
	}
}

// supersedeVersion records a newer version that the placement runs, leaving the fixture's superseded.
func (f *runReportFixture) supersedeVersion(t *testing.T) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `
WITH newer AS (
    INSERT INTO deployment_requests (resource_id, environment_id, spec, spec_version, trigger,
    requested_by_audit_id) SELECT resource_id, environment_id, spec, spec_version, 'deploy',
    requested_by_audit_id FROM deployments WHERE id = $1 RETURNING id
), superseded AS (
    INSERT INTO deployment_region_results(deployment_id,region,cluster_id,outcome,deployed,started_at,
    revision,snapshot,completed_at,superseded_by)
    SELECT deployment_id,region,cluster_id,'superseded',true,COALESCE(started_at,NOW()),desired_revision,rollout,
    NOW(),(SELECT id FROM newer)
    FROM placements WHERE deployment_id=$1
)
UPDATE placements SET deployment_id = (SELECT id FROM newer),status='running',deployed=true,started_at=NOW()
    WHERE deployment_id = $1`, f.deploymentID); err != nil {
		t.Fatalf("supersede the version: %v", err)
	}
}

func (f *runReportFixture) pruneToOne(t *testing.T) int {
	t.Helper()
	if _, err := f.queries.PruneDeploymentHistory(context.Background(), genDb.PruneDeploymentHistoryParams{
		ResourceID: f.resourceID, EnvironmentID: f.envID, Keep: 1,
	}); err != nil {
		t.Fatalf("prune: %v", err)
	}
	return f.count(t, `SELECT count(*) FROM deployments WHERE resource_id = $1`)
}

func TestJobRunHistoryKeepsEachRegionsNewestFinishedRun(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	ctx := context.Background()
	tick := time.Now().Truncate(time.Minute)
	f.record(t, f.report("job-a", jobFailed, tick))
	for i := 1; i <= 2; i++ {
		if _, err := f.pool.Exec(
			ctx,
			`
INSERT INTO job_runs (resource_id, environment_id, cluster_id, region, job_uid, trigger, scheduled_at,
                       finished_at, outcome)
VALUES ($1, $2, $3, 'us-va-1', $4, 'schedule', $5, $5, 'succeeded')`,
			f.resourceID,
			f.envID,
			f.otherCluster,
			uuid.NewString(),
			tick.Add(time.Duration(i)*time.Minute),
		); err != nil {
			t.Fatalf("record another region's run: %v", err)
		}
	}
	if _, err := f.queries.PruneJobRunHistory(ctx, genDb.PruneJobRunHistoryParams{
		ResourceID: f.resourceID, EnvironmentID: f.envID, Keep: 1,
	}); err != nil {
		t.Fatalf("prune: %v", err)
	}
	if got := f.regionStatus(t); got != resourcev1.ResourceStatus_RESOURCE_STATUS_DEGRADED {
		t.Fatalf("region status after another region's runs pruned history = %s, want its failure kept", got)
	}
}

func TestMissedReportAcknowledgesTheEnvironmentPlacement(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	report := &agentv1.JobMissedReport{
		PlacementId:        f.placementID.String(),
		PlacementNamespace: "loco-ws-test-environment",
		PlacementName:      "resource-test",
		Ticks: []*agentv1.JobMissedTick{
			missedTick(
				time.Now().Truncate(time.Minute),
				deploymentv1.JobMissedReason_JOB_MISSED_REASON_CLUSTER_DOWN,
				"",
			),
		},
	}
	var ack *agentv1.JobMissedAck
	session := newSyncSession(
		f.server,
		f.clusterID,
		func(response *agentv1.SyncResponse) error { ack = response.GetJobMissedAck(); return nil },
	)
	session.generation = f.generation
	settle, err := session.applyJobMissed(t.Context(), report)
	if err != nil {
		t.Fatal(err)
	}
	if ack != nil {
		t.Fatal("acknowledgement preceded settlement")
	}
	if settle == nil {
		t.Fatal("missing settlement")
	}
	if err := settle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ack.GetPlacementId() != report.GetPlacementId() ||
		ack.GetPlacementNamespace() != report.GetPlacementNamespace() ||
		ack.GetPlacementName() != report.GetPlacementName() {
		t.Fatalf("acknowledgement lost placement address: %+v", ack)
	}
	if len(ack.GetTicks()) != 1 ||
		!ack.GetTicks()[0].GetScheduledAt().AsTime().Equal(report.GetTicks()[0].GetScheduledAt().AsTime()) {
		t.Fatalf("acknowledged ticks = %v", ack.GetTicks())
	}
}
