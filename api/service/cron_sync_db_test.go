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
	cronRunning   = deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_RUNNING
	cronSucceeded = deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_SUCCEEDED
	cronFailed    = deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_FAILED
	cronCanceled  = deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_CANCELED
)

// cronFixture is a deployed resource the tests turn into a cron job, with its placement.
type cronFixture struct {
	*deployFixture
	server       *AgentServer
	placementID  uuid.UUID
	deploymentID uuid.UUID
	generation   int64
}

func newCronFixture(t *testing.T) *cronFixture {
	t.Helper()
	job := newCronJobFixture(t)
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
	return &cronFixture{
		deployFixture: f,
		server:        f.agentServer(),
		placementID:   placement.ID,
		deploymentID:  *placement.DeploymentID,
		generation:    generation,
	}
}

func (f *deployFixture) setCronSpec(t *testing.T, paused bool) {
	t.Helper()
	spec := `{"schedule":"* * * * *","regions":{"us-ca-1":{"enabled":true}},"paused":false}`
	if paused {
		spec = `{"schedule":"* * * * *","regions":{"us-ca-1":{"enabled":true}},"paused":true}`
	}
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE resource_environments SET spec = $2 WHERE resource_id = $1`, f.resourceID, spec); err != nil {
		t.Fatalf("set cron spec: %v", err)
	}
}

// limitRunHistory sets how many runs the resource's organization keeps per cron job and environment.
func (f *deployFixture) limitRunHistory(t *testing.T, keep int) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `
INSERT INTO org_limit_overrides (org_id, cron_run_history, reason)
SELECT w.org_id, $2, 'test' FROM resources r JOIN workspaces w ON w.id = r.workspace_id WHERE r.id = $1`,
		f.resourceID, keep); err != nil {
		t.Fatalf("set the run history limit: %v", err)
	}
}

func (f *cronFixture) report(
	jobUID string,
	outcome deploymentv1.CronRunOutcome,
	tick time.Time,
) *agentv1.CronRunReport {
	report := &agentv1.CronRunReport{
		PlacementId:  f.placementID.String(),
		JobUid:       jobUID,
		JobName:      "resource-" + f.resourceID.String() + "-1",
		DeploymentId: f.deploymentID.String(),
		ScheduledAt:  timestamppb.New(tick),
		Outcome:      outcome,
		StartedAt:    timestamppb.New(tick.Add(time.Second)),
		Attempts: []*agentv1.CronRunAttemptReport{{
			PodUid: jobUID + "-pod", PodName: "pod-1", StartedAt: timestamppb.New(tick.Add(time.Second)),
		}},
	}
	if outcome != cronRunning {
		report.FinishedAt = timestamppb.New(tick.Add(time.Minute))
		exit := int32(0)
		if outcome == cronFailed {
			exit = 1
		}
		report.Attempts[0].ExitCode = &exit
		report.Attempts[0].FinishedAt = report.GetFinishedAt()
	}
	return report
}

func (f *cronFixture) record(t *testing.T, report *agentv1.CronRunReport) deploymentv1.CronRunOutcome {
	t.Helper()
	outcome, err := f.server.recordCronRun(context.Background(), f.clusterID, f.generation, report)
	if err != nil {
		t.Fatalf("record cron run: %v", err)
	}
	return outcome
}

func (f *cronFixture) runs(t *testing.T) []genDb.CronRun {
	t.Helper()
	rows, err := f.queries.ListCronRuns(context.Background(), genDb.ListCronRunsParams{
		ResourceID: f.resourceID, EnvironmentID: f.envID, Outcomes: []string{}, RowLimit: 100,
	})
	if err != nil {
		t.Fatalf("list cron runs: %v", err)
	}
	return rows
}

func TestCronRunReportsAreIdempotentAndOnlyMoveForward(t *testing.T) {
	t.Parallel()
	f := newCronFixture(t)
	tick := time.Now().Truncate(time.Minute)

	if got := f.record(t, f.report("job-1", cronRunning, tick)); got != cronRunning {
		t.Fatalf("ack of the start = %s, want RUNNING", got)
	}
	if got := f.record(t, f.report("job-1", cronSucceeded, tick)); got != cronSucceeded {
		t.Fatalf("ack of the finish = %s, want SUCCEEDED", got)
	}
	if got := f.record(t, f.report("job-1", cronRunning, tick)); got != cronSucceeded {
		t.Fatalf("ack of a late start = %s, want the saved SUCCEEDED", got)
	}
	if got := f.record(t, f.report("job-1", cronSucceeded, tick)); got != cronSucceeded {
		t.Fatalf("ack of a replayed finish = %s, want SUCCEEDED", got)
	}

	runs := f.runs(t)
	if len(runs) != 1 {
		t.Fatalf("runs = %d, want one row for one Job", len(runs))
	}
	if runs[0].Outcome != genDb.CronRunOutcomeSucceeded || runs[0].FinishedAt == nil {
		t.Fatalf("run = %s finished %v, want succeeded with a finish time", runs[0].Outcome, runs[0].FinishedAt)
	}
	attempts, err := f.queries.ListCronRunAttempts(context.Background(), []uuid.UUID{runs[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(attempts) != 1 || attempts[0].ExitCode == nil || *attempts[0].ExitCode != 0 {
		t.Fatalf("attempts = %+v, want one that exited 0", attempts)
	}
}

func TestCronRunFailureRecordsOneEventAndDegradesTheRegion(t *testing.T) {
	t.Parallel()
	f := newCronFixture(t)
	tick := time.Now().Truncate(time.Minute)

	f.record(t, f.report("job-1", cronRunning, tick))
	f.record(t, f.report("job-1", cronFailed, tick))
	f.record(t, f.report("job-1", cronFailed, tick))
	if n := f.count(
		t,
		`SELECT count(*) FROM events WHERE resource_id = $1 AND type = '`+events.CronRunFailed+`'`,
	); n != 1 {
		t.Fatalf("cron.run.failed events = %d, want 1", n)
	}
	if got := f.regionStatus(t); got != resourcev1.ResourceStatus_RESOURCE_STATUS_DEGRADED {
		t.Fatalf("region status after a failed run = %s, want DEGRADED", got)
	}

	f.record(t, f.report("job-2", cronSucceeded, tick.Add(time.Minute)))
	if got := f.regionStatus(t); got != resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY {
		t.Fatalf("region status after a succeeded run = %s, want HEALTHY", got)
	}

	f.setCronSpec(t, true)
	if got := f.regionStatus(t); got != resourcev1.ResourceStatus_RESOURCE_STATUS_PAUSED {
		t.Fatalf("region status while paused = %s, want PAUSED", got)
	}
}

func (f *cronFixture) regionStatus(t *testing.T) resourcev1.ResourceStatus {
	t.Helper()
	server := &ResourceServer{queries: f.queries, clusterSilentAfter: ClusterSilentAfter(testHeartbeatInterval)}
	statuses, err := server.environmentStatuses(context.Background(), []uuid.UUID{f.resourceID})
	if err != nil {
		t.Fatalf("environment statuses: %v", err)
	}
	region := statuses[f.resourceID][0].GetRegions()[0]
	if region.GetCron() == nil {
		t.Fatal("a cron region has no cron status")
	}
	return region.GetStatus()
}

func TestCronRunReportForAGonePlacementIsAckedCanceled(t *testing.T) {
	t.Parallel()
	f := newCronFixture(t)
	report := f.report("job-1", cronSucceeded, time.Now())
	report.PlacementId = uuid.NewString()
	if got := f.record(t, report); got != cronCanceled {
		t.Fatalf("ack for an unknown placement = %s, want CANCELED", got)
	}
	if len(f.runs(t)) != 0 {
		t.Fatal("a report for an unknown placement saved a run")
	}
}

func TestManualCronRunReportAdvancesItsPendingRow(t *testing.T) {
	t.Parallel()
	f := newCronFixture(t)
	ctx := context.Background()
	var runID uuid.UUID
	if err := f.pool.QueryRow(ctx, `
INSERT INTO cron_runs (resource_id, environment_id, cluster_id, region, trigger, scheduled_at, outcome)
VALUES ($1, $2, $3, 'us-ca-1', 'manual', now(), 'pending') RETURNING id`,
		f.resourceID, f.envID, f.clusterID).Scan(&runID); err != nil {
		t.Fatalf("queue a manual run: %v", err)
	}
	report := f.report("job-m", cronFailed, time.Now())
	report.RunId = runID.String()
	if got := f.record(t, report); got != cronFailed {
		t.Fatalf("ack = %s, want FAILED", got)
	}
	runs := f.runs(t)
	if len(runs) != 1 || runs[0].ID != runID || runs[0].JobUid == nil || *runs[0].JobUid != "job-m" {
		t.Fatalf("runs = %+v, want the queued run carrying the Job", runs)
	}
}

func TestCronRunHistoryKeepsTheNewestRuns(t *testing.T) {
	t.Parallel()
	f := newCronFixture(t)
	f.limitRunHistory(t, 2)
	tick := time.Now().Truncate(time.Minute)
	for i := range 3 {
		f.record(t, f.report(uuid.NewString(), cronSucceeded, tick.Add(time.Duration(i)*time.Minute)))
	}
	runs := f.runs(t)
	if len(runs) != 2 || !runs[0].ScheduledAt.Equal(tick.Add(2*time.Minute)) {
		t.Fatalf("runs kept = %d, newest %v; want the newest 2", len(runs), runs[0].ScheduledAt)
	}
}

func (f *cronFixture) recordMissed(t *testing.T, ticks ...*agentv1.CronMissedTick) {
	t.Helper()
	report := &agentv1.CronMissedReport{PlacementId: f.placementID.String(), Ticks: ticks}
	if err := f.server.recordCronMissed(context.Background(), f.clusterID, f.generation, report); err != nil {
		t.Fatalf("record missed: %v", err)
	}
}

func missedTick(at time.Time, reason deploymentv1.CronMissedReason, blockedBy string) *agentv1.CronMissedTick {
	return &agentv1.CronMissedTick{ScheduledAt: timestamppb.New(at), Reason: reason, BlockedByJobName: blockedBy}
}

func TestMissedCronRunsAreRecordedOncePerScheduledTime(t *testing.T) {
	t.Parallel()
	f := newCronFixture(t)
	tick := time.Now().Truncate(time.Minute)
	running := f.report("job-1", cronRunning, tick)
	f.record(t, running)
	stillRunning := deploymentv1.CronMissedReason_CRON_MISSED_REASON_STILL_RUNNING
	ticks := []*agentv1.CronMissedTick{
		missedTick(tick.Add(time.Minute), stillRunning, running.GetJobName()),
		missedTick(tick.Add(2*time.Minute), stillRunning, running.GetJobName()),
		missedTick(tick.Add(3*time.Minute), deploymentv1.CronMissedReason_CRON_MISSED_REASON_CLUSTER_DOWN, ""),
	}
	f.recordMissed(t, ticks...)
	f.recordMissed(t, ticks...)
	f.recordMissed(t, missedTick(tick, deploymentv1.CronMissedReason_CRON_MISSED_REASON_CLUSTER_DOWN, ""))

	runs := f.runs(t)
	if len(runs) != 4 {
		t.Fatalf("runs = %d, want the running run and three missed runs, the run's own time not missed", len(runs))
	}
	blocker := runs[3].ID
	for i, run := range runs[:3] {
		reported := ticks[2-i]
		if run.Outcome != genDb.CronRunOutcomeMissed || !run.ScheduledAt.Equal(reported.GetScheduledAt().AsTime()) {
			t.Fatalf("run %d = %s at %v, want missed at %v", i, run.Outcome, run.ScheduledAt, reported.GetScheduledAt())
		}
		if run.MissedReason == nil || *run.MissedReason != cronMissedReasonName(reported.GetReason()) {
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
		`SELECT count(*) FROM events WHERE resource_id = $1 AND type = '`+events.CronRunMissed+`'`,
	); n != 2 {
		t.Fatalf("cron.run.missed events = %d, want one per reason", n)
	}
}

func TestARunReportReplacesAMissedRunOfItsScheduledTime(t *testing.T) {
	t.Parallel()
	f := newCronFixture(t)
	tick := time.Now().Truncate(time.Minute)
	f.recordMissed(t, missedTick(tick, deploymentv1.CronMissedReason_CRON_MISSED_REASON_CLUSTER_DOWN, ""))
	if got := f.record(t, f.report("job-late", cronSucceeded, tick)); got != cronSucceeded {
		t.Fatalf("ack = %s, want SUCCEEDED", got)
	}
	runs := f.runs(t)
	if len(runs) != 1 || runs[0].Outcome != genDb.CronRunOutcomeSucceeded || runs[0].MissedReason != nil {
		t.Fatalf("runs = %+v, want the missed time turned into the succeeded run", runs)
	}
	if runs[0].JobUid == nil || *runs[0].JobUid != "job-late" {
		t.Fatalf("run Job = %v, want job-late", runs[0].JobUid)
	}
	attempts := `SELECT count(*) FROM cron_run_attempts a JOIN cron_runs c ON c.id = a.run_id WHERE c.resource_id = $1`
	if n := f.count(t, attempts); n != 1 {
		t.Fatalf("attempts = %d, want the report's one", n)
	}
}

func TestCronRunHistoryCountsMissedRuns(t *testing.T) {
	t.Parallel()
	f := newCronFixture(t)
	f.limitRunHistory(t, 2)
	tick := time.Now().Truncate(time.Minute)
	f.record(t, f.report(uuid.NewString(), cronSucceeded, tick))
	f.record(t, f.report(uuid.NewString(), cronSucceeded, tick.Add(time.Minute)))
	f.recordMissed(t, missedTick(tick.Add(2*time.Minute), deploymentv1.CronMissedReason_CRON_MISSED_REASON_BACKLOG, ""))
	runs := f.runs(t)
	if len(runs) != 2 || runs[0].Outcome != genDb.CronRunOutcomeMissed ||
		!runs[1].ScheduledAt.Equal(tick.Add(time.Minute)) {
		t.Fatalf("runs kept = %+v; want the missed run and the newest succeeded run", runs)
	}
}

func TestCronRunHistoryKeepsARunningRunAndTheNewestFinishedOneBehindMissedRuns(t *testing.T) {
	t.Parallel()
	f := newCronFixture(t)
	f.limitRunHistory(t, 2)
	tick := time.Now().Truncate(time.Minute)
	finished := f.report("job-done", cronSucceeded, tick)
	f.record(t, finished)
	running := f.report("job-long", cronRunning, tick.Add(time.Minute))
	running.JobName = "job-long"
	f.record(t, running)
	ticks := make([]*agentv1.CronMissedTick, 0, 5)
	for i := range 5 {
		ticks = append(ticks, missedTick(tick.Add(time.Duration(i+2)*time.Minute),
			deploymentv1.CronMissedReason_CRON_MISSED_REASON_STILL_RUNNING, running.GetJobName()))
	}
	f.recordMissed(t, ticks...)
	f.recordMissed(t, ticks...)

	if n := f.count(
		t,
		`SELECT count(*) FROM events WHERE resource_id = $1 AND type = '`+events.CronRunMissed+`'`,
	); n != 1 {
		t.Fatalf("cron.run.missed events = %d, want one: a replayed report brings back no pruned time", n)
	}
	outcomes := map[genDb.CronRunOutcome]int{}
	for _, run := range f.runs(t) {
		outcomes[run.Outcome]++
	}
	want := map[genDb.CronRunOutcome]int{
		genDb.CronRunOutcomeRunning: 1, genDb.CronRunOutcomeSucceeded: 1, genDb.CronRunOutcomeMissed: 2,
	}
	if !maps.Equal(outcomes, want) {
		t.Fatalf("runs kept = %v, want the running run, the newest finished run and the newest 2 missed", outcomes)
	}
}

func TestAReplayedMissedReportSkipsATimePrunedAtATieWithAnotherRegion(t *testing.T) {
	t.Parallel()
	f := newCronFixture(t)
	ctx := context.Background()
	f.limitRunHistory(t, 3)
	tick := time.Now().Truncate(time.Minute)
	ticks := []*agentv1.CronMissedTick{
		missedTick(tick, deploymentv1.CronMissedReason_CRON_MISSED_REASON_CLUSTER_DOWN, ""),
		missedTick(tick.Add(time.Minute), deploymentv1.CronMissedReason_CRON_MISSED_REASON_CLUSTER_DOWN, ""),
	}
	f.recordMissed(t, ticks...)
	for _, tk := range ticks {
		if _, err := f.pool.Exec(ctx, `
INSERT INTO cron_runs (resource_id, environment_id, cluster_id, region, trigger, scheduled_at, outcome,
    missed_reason)
VALUES ($1, $2, $3, 'us-va-1', 'schedule', $4, 'missed', 'cluster_down')`,
			f.resourceID, f.envID, f.otherCluster, tk.GetScheduledAt().AsTime()); err != nil {
			t.Fatalf("record another region's missed run: %v", err)
		}
	}
	if _, err := f.queries.PruneCronRunHistory(ctx, genDb.PruneCronRunHistoryParams{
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
		`SELECT count(*) FROM events WHERE resource_id = $1 AND type = '`+events.CronRunMissed+`'`,
	); n != 1 {
		t.Fatalf("cron.run.missed events = %d, want the first report's only", n)
	}
}

func TestDeploymentHistoryKeepsTheVersionOfAnUnfinishedRun(t *testing.T) {
	t.Parallel()
	f := newCronFixture(t)
	tick := time.Now()
	f.record(t, f.report("job-1", cronRunning, tick))
	f.supersedeVersion(t)
	if n := f.pruneToOne(t); n != 2 {
		t.Fatalf("deployments while the run goes = %d, want its version kept", n)
	}
	f.record(t, f.report("job-1", cronSucceeded, tick))
	if n := f.pruneToOne(t); n != 1 {
		t.Fatalf("deployments after the run finished = %d, want its version pruned", n)
	}
}

func TestCronReportsFromAReplacedStreamAreNotAcked(t *testing.T) {
	t.Parallel()
	f := newCronFixture(t)
	ctx := context.Background()
	if _, err := f.queries.BeginClusterSync(ctx, f.clusterID); err != nil {
		t.Fatalf("begin a newer sync: %v", err)
	}
	if _, err := f.server.recordCronRun(
		ctx,
		f.clusterID,
		f.generation,
		f.report("job-1", cronSucceeded, time.Now()),
	); err == nil {
		t.Fatal("a run report from a replaced stream was acked")
	}
	missed := &agentv1.CronMissedReport{PlacementId: f.placementID.String(), Ticks: []*agentv1.CronMissedTick{
		missedTick(time.Now(), deploymentv1.CronMissedReason_CRON_MISSED_REASON_CLUSTER_DOWN, ""),
	}}
	if err := f.server.recordCronMissed(ctx, f.clusterID, f.generation, missed); err == nil {
		t.Fatal("a missed report from a replaced stream was acked")
	}
	if len(f.runs(t)) != 0 {
		t.Fatal("a replaced stream's report saved a run")
	}
}

func TestCronRunReportKeepsOnlyVersionsOfItsResource(t *testing.T) {
	t.Parallel()
	f := newCronFixture(t)
	report := f.report("job-1", cronRunning, time.Now())
	report.DeploymentId = uuid.NewString()
	if got := f.record(t, report); got != cronRunning {
		t.Fatalf("ack = %s, want RUNNING", got)
	}
	if runs := f.runs(t); len(runs) != 1 || runs[0].DeploymentID != nil {
		t.Fatalf("runs = %+v, want one run without a version", runs)
	}
}

func TestManualCronRunReportFromAnotherJobLeavesTheRun(t *testing.T) {
	t.Parallel()
	f := newCronFixture(t)
	var runID uuid.UUID
	if err := f.pool.QueryRow(context.Background(), `
INSERT INTO cron_runs (resource_id, environment_id, cluster_id, region, trigger, scheduled_at, outcome, job_uid)
VALUES ($1, $2, $3, 'us-ca-1', 'manual', now(), 'running', 'job-a') RETURNING id`,
		f.resourceID, f.envID, f.clusterID).Scan(&runID); err != nil {
		t.Fatalf("start a manual run: %v", err)
	}
	report := f.report("job-b", cronSucceeded, time.Now())
	report.RunId = runID.String()
	if got := f.record(t, report); got != cronCanceled {
		t.Fatalf("ack for another Job = %s, want CANCELED", got)
	}
	if runs := f.runs(t); runs[0].Outcome != genDb.CronRunOutcomeRunning {
		t.Fatalf("run outcome = %s, want it left running", runs[0].Outcome)
	}
}

func TestDeploymentHistoryKeepsVersionsTheInventoryHolds(t *testing.T) {
	t.Parallel()
	f := newCronFixture(t)
	ctx := context.Background()
	f.supersedeVersion(t)
	session := newSyncSession(f.server, f.clusterID, func(*agentv1.SyncResponse) error { return nil })
	inventory := func(held ...string) {
		t.Helper()
		if _, _, err := session.recordPlacementInventory(ctx, &agentv1.Inventory{Entries: []*agentv1.InventoryEntry{{
			PlacementId: f.placementID.String(), Revision: 1, CronDeploymentIds: held,
		}}}); err != nil {
			t.Fatalf("record inventory: %v", err)
		}
	}
	inventory(f.deploymentID.String())
	if n := f.pruneToOne(t); n != 2 {
		t.Fatalf("deployments while a Job of the old version is held = %d, want it kept", n)
	}
	inventory()
	if n := f.pruneToOne(t); n != 1 {
		t.Fatalf("deployments once no Job is held = %d, want the old version pruned", n)
	}
}

// supersedeVersion records a newer version that the placement runs, leaving the fixture's superseded.
func (f *cronFixture) supersedeVersion(t *testing.T) {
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

func (f *cronFixture) pruneToOne(t *testing.T) int {
	t.Helper()
	if _, err := f.queries.PruneDeploymentHistory(context.Background(), genDb.PruneDeploymentHistoryParams{
		ResourceID: f.resourceID, EnvironmentID: f.envID, Keep: 1,
	}); err != nil {
		t.Fatalf("prune: %v", err)
	}
	return f.count(t, `SELECT count(*) FROM deployments WHERE resource_id = $1`)
}

func TestCronRunHistoryKeepsEachRegionsNewestFinishedRun(t *testing.T) {
	t.Parallel()
	f := newCronFixture(t)
	ctx := context.Background()
	tick := time.Now().Truncate(time.Minute)
	f.record(t, f.report("job-a", cronFailed, tick))
	for i := 1; i <= 2; i++ {
		if _, err := f.pool.Exec(
			ctx,
			`
INSERT INTO cron_runs (resource_id, environment_id, cluster_id, region, job_uid, trigger, scheduled_at,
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
	if _, err := f.queries.PruneCronRunHistory(ctx, genDb.PruneCronRunHistoryParams{
		ResourceID: f.resourceID, EnvironmentID: f.envID, Keep: 1,
	}); err != nil {
		t.Fatalf("prune: %v", err)
	}
	if got := f.regionStatus(t); got != resourcev1.ResourceStatus_RESOURCE_STATUS_DEGRADED {
		t.Fatalf("region status after another region's runs pruned history = %s, want its failure kept", got)
	}
}
