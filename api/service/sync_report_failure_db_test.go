package service

import (
	"testing"

	"github.com/google/uuid"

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

func TestAStatusTheAPIFailedToSaveIsSavedOnTheNextStream(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	p := f.placement(t, f.clusterID)
	status := statusReport(p.ID, p.DesiredRevision, 1)
	discard := func(*agentv1.SyncResponse) error { return nil }

	restore := failPlacementWrites(t, f)
	if err := newSyncSession(f.agentServer(), f.clusterID, discard).handleNow(t.Context(), status); err == nil {
		t.Fatal("the stream goes on after losing a status, so the agent never sends it again")
	}
	restore()

	if err := newSyncSession(f.agentServer(), f.clusterID, discard).handleNow(t.Context(), status); err != nil {
		t.Fatalf("replay the status: %v", err)
	}
	if got := f.placement(t, f.clusterID); got.ReadyReplicas != 1 {
		t.Fatalf("ready replicas after the replay = %d, want 1", got.ReadyReplicas)
	}
}

func TestAnApplyFailureTheAPIFailedToSaveIsReportedOnTheNextStream(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	p := f.placement(t, f.clusterID)
	refused := &agentv1.SyncRequest{Message: &agentv1.SyncRequest_Applied{Applied: &agentv1.Applied{
		PlacementId: p.ID.String(), Revision: p.DesiredRevision, Error: "quota exceeded",
	}}}
	// The agent applies each placement a stream sends and reports the result on that stream.
	applyAll := func(session *syncSession, sent *sentMessages) error {
		if err := session.sendPendingNow(t.Context()); err != nil {
			t.Fatalf("send pending: %v", err)
		}
		if msgs := sent.take(); len(msgs) != 1 || msgs[0].GetApply().GetPlacementId() != p.ID.String() {
			t.Fatalf("sent %v, want the placement", msgs)
		}
		return session.handleNow(t.Context(), refused)
	}

	restore := failPlacementWrites(t, f)
	sent := &sentMessages{}
	if err := applyAll(newSyncSession(f.agentServer(), f.clusterID, sent.send), sent); err == nil {
		t.Fatal("the stream goes on after losing an apply failure")
	}
	restore()

	if err := applyAll(newSyncSession(f.agentServer(), f.clusterID, sent.send), sent); err != nil {
		t.Fatalf("report the failure again: %v", err)
	}
	if got := f.placement(t, f.clusterID).AppliedError; got == nil || *got != "quota exceeded" {
		t.Fatalf("apply error = %v, want the agent's", got)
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
