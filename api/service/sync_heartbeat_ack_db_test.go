package service

import (
	"testing"
	"time"

	"github.com/team-loco/loco/api/db/dbtest"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
)

// nextAck reports whether a HeartbeatAck arrives within wait.
func nextAck(received <-chan *agentv1.SyncResponse, wait time.Duration) bool {
	for deadline := time.After(wait); ; {
		select {
		case msg := <-received:
			if msg.GetHeartbeatAck() != nil {
				return true
			}
		case <-deadline:
			return false
		}
	}
}

func TestHeartbeatAcksFollowReportsBeingSaved(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	p := f.placement(t, f.clusterID)
	received := make(chan *agentv1.SyncResponse, 64)
	stream := openReportStreamReceiving(t, startSyncServer(t, f), f.clusterID, received)
	if !nextAck(received, 5*time.Second) {
		t.Fatal("the API did not answer the agent's first message")
	}
	if _, err := f.pool.Exec(t.Context(),
		`DELETE FROM cluster_heartbeats WHERE cluster_id = $1`, f.clusterID); err != nil {
		t.Fatal(err)
	}

	// The first status waits for the held resource, the queue fills, and the heartbeat stays unread.
	release := holdResource(t, f)
	backlog := make([]*agentv1.SyncRequest, 0, syncReportQueue+3)
	for i := range syncReportQueue + 2 {
		backlog = append(backlog, statusReport(p.ID, p.DesiredRevision, int32(i%2)))
	}
	report(stream, append(backlog, heartbeatReport())...)
	dbtest.WaitForLockWaiters(t, f.pool, 1)
	if nextAck(received, 2*heartbeatAckInterval) {
		t.Fatal("the API answered while it saved nothing")
	}

	release()
	if !nextAck(received, 5*time.Second) {
		t.Fatal("the API did not answer while it saved the backlog")
	}
	if f.heartbeatAt(t) != nil {
		t.Fatal("the heartbeat was read before the answer, so the backlog was too short to test")
	}
}

func TestOnlyTheAgentsMessagesAreAnswered(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.queued(t)
	session, sent := f.dispatchSession()
	if err := session.sendPendingNow(t.Context()); err != nil {
		t.Fatal(err)
	}
	if started := startedBuilds(sent.take()); len(started) != 1 {
		t.Fatalf("started %v, want the queued build", started)
	}
	if len(session.handled) != 0 {
		t.Fatal("sending a build counted as a message from the agent")
	}
	if err := session.handleNow(t.Context(), heartbeatReport()); err != nil {
		t.Fatal(err)
	}
	if len(session.handled) != 1 {
		t.Fatal("a heartbeat did not count as a message from the agent")
	}
}
