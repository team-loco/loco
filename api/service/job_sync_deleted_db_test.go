package service

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/limits"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
)

// placeInPreview places the job in a new preview too and returns the preview and the placement.
func (f *runReportFixture) placeInPreview(t *testing.T) (preview, placement uuid.UUID) {
	t.Helper()
	preview = f.addPreview(t, f.envID, "pr-7", time.Now().Add(time.Hour))
	if err := f.pool.QueryRow(t.Context(), `
INSERT INTO placements (resource_id, environment_id, cluster_id, region, deployment_id, desired_spec)
SELECT resource_id, $2, cluster_id, region, deployment_id, desired_spec FROM placements WHERE id = $1
RETURNING id`, f.placementID, preview).Scan(&placement); err != nil {
		t.Fatal(err)
	}
	return preview, placement
}

func TestJobReportsFromADeletedEnvironmentAreAcknowledged(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	preview, deleted := f.placeInPreview(t)
	environments := NewEnvironmentServer(f.pool, f.queries, testKeys("k1"), limits.Defaults(), nil, nil)
	if _, err := environments.DeleteEnvironment(f.tenant.owner(t), &environmentv1.DeleteEnvironmentRequest{
		EnvironmentId: preview.String(),
	}); err != nil {
		t.Fatal(err)
	}

	received := make(chan *agentv1.SyncResponse, 100)
	stream := openReportStreamReceiving(t, startSyncServer(t, f.deployFixture), f.clusterID, received)
	tick := time.Now().Truncate(time.Minute)
	run := f.report("deleted-run", jobSucceeded, tick)
	run.PlacementId = deleted.String()
	missed := &agentv1.JobMissedReport{
		PlacementId: deleted.String(), PlacementNamespace: "pr-7", PlacementName: "job",
		Ticks: []*agentv1.JobMissedTick{{
			ScheduledAt: timestamppb.New(tick), Reason: deploymentv1.JobMissedReason_JOB_MISSED_REASON_CLUSTER_DOWN,
		}},
	}
	for _, request := range []*agentv1.SyncRequest{
		{Message: &agentv1.SyncRequest_JobRun{JobRun: run}},
		{Message: &agentv1.SyncRequest_JobMissed{JobMissed: missed}},
		{Message: &agentv1.SyncRequest_JobRun{JobRun: f.report("live-run", jobSucceeded, tick)}},
	} {
		if err := stream.Send(request); err != nil {
			t.Fatal(err)
		}
	}
	acknowledged := map[string]deploymentv1.JobRunOutcome{}
	ticks := 0
	for deadline := time.After(10 * time.Second); len(acknowledged) < 2 || ticks == 0; {
		select {
		case msg := <-received:
			if ack := msg.GetJobRunAck(); ack != nil {
				acknowledged[ack.GetJobUid()] = ack.GetOutcome()
			}
			ticks += len(msg.GetJobMissedAck().GetTicks())
		case <-deadline:
			t.Fatalf("acknowledged runs %v and %d missed runs, want two runs and a missed one", acknowledged, ticks)
		}
	}
	if acknowledged["deleted-run"] != jobCanceled || acknowledged["live-run"] != jobSucceeded {
		t.Errorf("acknowledged runs %v, want the deleted one canceled and the live one succeeded", acknowledged)
	}
	if runs := f.runs(t); len(runs) != 1 || *runs[0].JobUid != "live-run" {
		t.Errorf("saved runs %v, want only the live one", runs)
	}
}

func TestAJobReportThatWaitsForItsEnvironmentsDeletionIsAcknowledged(t *testing.T) {
	t.Parallel()
	f := newRunReportFixture(t)
	preview, placement := f.placeInPreview(t)
	deletion, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deletion.Rollback(t.Context()) }()
	if _, err = deletion.Exec(t.Context(), `SELECT FROM resources WHERE id = $1 FOR UPDATE`, f.resourceID); err != nil {
		t.Fatal(err)
	}
	report := f.report("job-1", jobSucceeded, time.Now().Truncate(time.Minute))
	report.PlacementId = placement.String()
	recorded := make(chan error, 1)
	go func() {
		outcome, recordErr := f.server.recordJobRun(t.Context(), f.clusterID, f.generation, report)
		if recordErr == nil && outcome != jobCanceled {
			recordErr = fmt.Errorf("outcome = %v, want canceled", outcome)
		}
		recorded <- recordErr
	}()
	waitForBlocked(t, f.pool, "GetJobPlacement")
	if _, err = deletion.Exec(t.Context(), `DELETE FROM environments WHERE id = $1`, preview); err != nil {
		t.Fatal(err)
	}
	if err = deletion.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = <-recorded; err != nil {
		t.Fatal(err)
	}
}
