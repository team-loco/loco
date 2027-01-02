package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// failPlacementWrites makes every placement update fail as a full database does, until the returned
// function runs.
func failPlacementWrites(t *testing.T, f *deployFixture) func() {
	t.Helper()
	const create = `CREATE FUNCTION refuse_write() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN RAISE EXCEPTION 'could not extend file' USING ERRCODE = '53100'; END $$;
		CREATE TRIGGER refuse_write BEFORE UPDATE ON placements FOR EACH ROW EXECUTE FUNCTION refuse_write()`
	if _, err := f.pool.Exec(t.Context(), create); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if _, err := f.pool.Exec(t.Context(), `DROP TRIGGER refuse_write ON placements`); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAStatusTheAPIFailedToSaveIsSavedAfterALaterHeartbeat(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	p := f.placement(t, f.clusterID)
	session, _ := f.dispatchSession()
	buildID := f.queued(t)
	if err := session.sendPendingNow(t.Context()); err != nil {
		t.Fatal(err)
	}

	restore := failPlacementWrites(t, f.deployFixture)
	// The heartbeat tries the status again while it still cannot be saved.
	for _, msg := range []*agentv1.SyncRequest{statusReport(p.ID, p.DesiredRevision, 1), heartbeatReport()} {
		if err := session.handleNow(t.Context(), msg); err != nil {
			t.Fatalf("one placement's status ended the cluster's stream: %v", err)
		}
	}
	running := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_RUNNING)
	if err := session.handleBuildStatus(t.Context(), running); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, f.get(t, buildID), buildv1.BuildStatus_BUILD_STATUS_RUNNING)
	restore()

	if err := session.handleNow(t.Context(), heartbeatReport()); err != nil {
		t.Fatal(err)
	}
	if got := f.placement(t, f.clusterID); got.ReadyReplicas != 1 {
		t.Fatalf("ready replicas after the heartbeat = %d, want 1", got.ReadyReplicas)
	}
}

func TestANewerStatusReplacesOneTheAPIFailedToSave(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	p := f.placement(t, f.clusterID)
	session := newSyncSession(f.agentServer(), f.clusterID, func(*agentv1.SyncResponse) error { return nil })

	restore := failPlacementWrites(t, f)
	if err := session.handleNow(t.Context(), statusReport(p.ID, p.DesiredRevision, 1)); err != nil {
		t.Fatal(err)
	}
	restore()
	for _, msg := range []*agentv1.SyncRequest{statusReport(p.ID, p.DesiredRevision, 2), heartbeatReport()} {
		if err := session.handleNow(t.Context(), msg); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.placement(t, f.clusterID); got.ReadyReplicas != 2 {
		t.Fatalf("ready replicas = %d, want the newer status's 2", got.ReadyReplicas)
	}
}

func TestAnApplyFailureTheAPIFailedToSaveIsSavedAfterALaterHeartbeat(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	p := f.placement(t, f.clusterID)
	refused := &agentv1.SyncRequest{Message: &agentv1.SyncRequest_Applied{Applied: &agentv1.Applied{
		PlacementId: p.ID.String(), Revision: p.DesiredRevision, Error: testApplyFailure,
	}}}
	session := newSyncSession(f.agentServer(), f.clusterID, func(*agentv1.SyncResponse) error { return nil })

	restore := failPlacementWrites(t, f)
	if err := session.handleNow(t.Context(), refused); err != nil {
		t.Fatalf("an apply failure that was not saved ended the stream: %v", err)
	}
	restore()
	if err := session.handleNow(t.Context(), heartbeatReport()); err != nil {
		t.Fatal(err)
	}
	if got := f.placement(t, f.clusterID).AppliedError; got == nil || *got != testApplyFailure {
		t.Fatalf("apply error = %v, want the agent's", got)
	}
}

func TestAJobRunTheAPIFailedToSaveIsAcknowledgedOnceSaved(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	var acks []*agentv1.JobRunAck
	session := newSyncSession(f.server, f.clusterID, func(msg *agentv1.SyncResponse) error {
		if ack := msg.GetJobRunAck(); ack != nil {
			acks = append(acks, ack)
		}
		return nil
	})
	session.generation = f.generation
	if _, err := f.pool.Exec(t.Context(), `ALTER TABLE job_runs RENAME TO job_runs_gone`); err != nil {
		t.Fatal(err)
	}
	run := &agentv1.SyncRequest{Message: &agentv1.SyncRequest_JobRun{
		JobRun: f.report("job-1", jobSucceeded, time.Now().Truncate(time.Minute)),
	}}
	if err := session.handleNow(t.Context(), run); err != nil {
		t.Fatalf("a job run that was not saved ended the stream: %v", err)
	}
	if len(acks) != 0 {
		t.Fatalf("acknowledged %v before the run was saved", acks)
	}
	if _, err := f.pool.Exec(t.Context(), `ALTER TABLE job_runs_gone RENAME TO job_runs`); err != nil {
		t.Fatal(err)
	}
	if err := session.handleNow(t.Context(), heartbeatReport()); err != nil {
		t.Fatal(err)
	}
	if len(acks) != 1 || acks[0].GetJobUid() != "job-1" || len(f.runs(t)) != 1 {
		t.Fatalf("acks %v and runs %v, want the run saved and acknowledged", acks, f.runs(t))
	}
}

func TestAMissedTickWaitsForTheUnsavedRunThatBlockedIt(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	session := newSyncSession(f.server, f.clusterID, func(*agentv1.SyncResponse) error { return nil })
	session.generation = f.generation
	tick := time.Now().Truncate(time.Minute)
	blocker := f.report("job-1", jobRunning, tick)
	missed := &agentv1.JobMissedReport{
		PlacementId: f.placementID.String(), PlacementNamespace: defaultEnvironmentName, PlacementName: testJobUID,
		Ticks: []*agentv1.JobMissedTick{{
			ScheduledAt:      timestamppb.New(tick.Add(time.Minute)),
			Reason:           deploymentv1.JobMissedReason_JOB_MISSED_REASON_STILL_RUNNING,
			BlockedByJobName: blocker.GetJobName(),
		}},
	}
	if _, err := f.pool.Exec(t.Context(), `ALTER TABLE job_runs RENAME TO job_runs_gone`); err != nil {
		t.Fatal(err)
	}
	run := &agentv1.SyncRequest{Message: &agentv1.SyncRequest_JobRun{JobRun: blocker}}
	if err := session.handleNow(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `ALTER TABLE job_runs_gone RENAME TO job_runs`); err != nil {
		t.Fatal(err)
	}
	// The first heartbeat saves the run, and the second the tick when it was tried before the run.
	for _, msg := range []*agentv1.SyncRequest{
		{Message: &agentv1.SyncRequest_JobMissed{JobMissed: missed}}, heartbeatReport(), heartbeatReport(),
	} {
		if err := session.handleNow(t.Context(), msg); err != nil {
			t.Fatal(err)
		}
	}
	var linked int
	if err := f.pool.QueryRow(t.Context(), `
SELECT count(*) FROM job_runs missed JOIN job_runs blocker ON blocker.id = missed.blocked_by_run_id
WHERE missed.outcome = 'missed' AND blocker.job_uid = 'job-1'`).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if linked != 1 {
		t.Fatalf("missed ticks linked to the run that blocked them = %d, want 1", linked)
	}
}

func TestAnInventoryTheAPIFailedToSaveEndsTheStream(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	p := f.placement(t, f.clusterID)
	session := newSyncSession(f.agentServer(), f.clusterID, func(*agentv1.SyncResponse) error { return nil })
	failPlacementWrites(t, f)
	if err := session.reconcileInventory(t.Context(), &agentv1.Inventory{Entries: []*agentv1.InventoryEntry{{
		PlacementId: p.ID.String(), Revision: p.DesiredRevision,
	}}}); err == nil {
		t.Fatal("an inventory that was not saved kept the stream, want an error that ends it")
	}
}

func TestReportTextIsSavedWithoutNULs(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	p := f.placement(t, f.clusterID)
	status := statusReport(p.ID, p.DesiredRevision, 1)
	status.GetStatus().Replicas = []*deploymentv1.Replica{
		{Uid: "a", State: string(loco.ReplicaStarting), Detail: "exit\x00 code 1"},
	}
	session := newSyncSession(f.agentServer(), f.clusterID, func(*agentv1.SyncResponse) error { return nil })
	if err := session.handleNow(t.Context(), status); err != nil {
		t.Fatalf("report the status: %v", err)
	}
	var detail string
	if err := f.pool.QueryRow(t.Context(),
		`SELECT rollout->'replicas'->0->>'detail' FROM placements WHERE id = $1`, p.ID).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	if detail != "exit code 1" {
		t.Fatalf("saved detail = %q, want %q", detail, "exit code 1")
	}
}

func TestAStatusThatCanNeverBeSavedKeepsTheStream(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	p := f.placement(t, f.clusterID)
	session := newSyncSession(f.agentServer(), f.clusterID, func(*agentv1.SyncResponse) error { return nil })
	for name, change := range map[string]func(*agentv1.PlacementStatus){
		"malformed deployment id": func(s *agentv1.PlacementStatus) { s.DeploymentId = "deployment" },
		"deleted deployment":      func(s *agentv1.PlacementStatus) { s.DeploymentId = uuid.NewString() },
	} {
		status := statusReport(p.ID, p.DesiredRevision, 1)
		change(status.GetStatus())
		if err := session.handleNow(t.Context(), status); err != nil {
			t.Errorf("%s ended the stream: %v", name, err)
		}
		if got := f.placement(t, f.clusterID); got.ReadyReplicas != 0 {
			t.Errorf("%s was partly saved", name)
		}
	}
	if err := session.handleNow(t.Context(), statusReport(p.ID, p.DesiredRevision, 1)); err != nil {
		t.Fatal(err)
	}
	if got := f.placement(t, f.clusterID); got.ReadyReplicas != 1 {
		t.Fatalf("ready replicas = %d, want 1", got.ReadyReplicas)
	}
}

func TestABuildMessageIsSavedWithoutNULs(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, _ := f.dispatchSession()
	id := f.queued(t)
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatal(err)
	}
	failed := buildStatus(id, agentv1.BuildPhase_BUILD_PHASE_FAILED)
	failed.Message = "exit\x00 code 1"
	if err := session.handleBuildStatus(f.ctx, failed); err != nil {
		t.Fatalf("report the build: %v", err)
	}
	if got := f.get(t, id); got.GetStatus() != buildv1.BuildStatus_BUILD_STATUS_FAILED ||
		got.GetMessage() != "exit code 1" {
		t.Fatalf("build = %s %q, want failed %q", got.GetStatus(), got.GetMessage(), "exit code 1")
	}
}
